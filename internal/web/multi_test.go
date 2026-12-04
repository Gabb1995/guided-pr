package web

import (
	"strings"
	"testing"

	"github.com/Gabb1995/guided-pr/internal/deck"
	"github.com/Gabb1995/guided-pr/internal/session"
)

// multiSession creates a session over two pull requests in different repositories. The fake forge returns
// the same patch for both, so the related PR's hunk ID collides and must be re-keyed.
func (h *harness) multiSession() (string, session.Snapshot) {
	var created struct {
		ID           string
		PullRequests []struct{ Key string }
	}
	urls := []string{"https://gitlab.com/acme/web/-/merge_requests/7", "https://gitlab.com/acme/api/-/merge_requests/9"}
	if code := h.call("POST", "/api/sessions", map[string]any{"pullRequestUrls": urls}, &created); code != 201 {
		h.t.Fatalf("create multi session: %d", code)
	}
	if len(created.PullRequests) != 2 || created.PullRequests[1].Key != "acme/api#9" {
		h.t.Fatalf("pullRequests = %+v", created.PullRequests)
	}
	var snap session.Snapshot
	h.call("GET", "/api/sessions/"+created.ID+"/bundle", nil, &snap)
	return created.ID, snap
}

func multiDeck(snap session.Snapshot) deck.Deck {
	web, api := snap.Files[0].Hunks[0].ID, snap.Related[0].Files[0].Hunks[0].ID
	return deck.Deck{SchemaVersion: deck.SchemaVersion, Source: deck.Source{SessionID: snap.SessionID, HeadSHA: snap.PullRequest.HeadSHA},
		Intro: deck.Intro{Title: "Guard on both sides", Story: "The API and the page change together."},
		Chapters: []deck.Chapter{{ID: "guard", Title: "The guard", Slides: []deck.Slide{
			{ID: "api", Title: "The API guards", Say: "Server side.", Blocks: []deck.Block{{Type: "hunk", HunkID: api},
				{Type: "code", PR: "api", Path: "src/caller.php", Ref: "head", StartLine: 2, EndLine: 3}}},
			{ID: "web", Title: "The page follows", Say: "Client side.", Blocks: []deck.Block{{Type: "hunk", HunkID: web}}},
		}}}}
}

func TestMultiSessionKeepsHunksApartAndReadsEachRepo(t *testing.T) {
	h := newHarness(t)
	id, snap := h.multiSession()

	if !snap.IsMulti() || snap.Related[0].Key != "acme/api#9" {
		t.Fatalf("related = %+v", snap.Related)
	}
	web, api := snap.Files[0].Hunks[0].ID, snap.Related[0].Files[0].Hunks[0].ID
	if web == api {
		t.Fatal("identical changes in two repositories must get different hunk IDs")
	}

	partial := multiDeck(snap)
	partial.Chapters[0].Slides = partial.Chapters[0].Slides[:1]
	var e struct{ Error string }
	if code := h.call("PUT", "/api/sessions/"+id+"/deck", partial, &e); code != 422 || !strings.Contains(e.Error, web) {
		t.Fatalf("every PR's hunks must be shown: %d %q", code, e.Error)
	}
	unknown := multiDeck(snap)
	unknown.Chapters[0].Slides[0].Blocks[1].PR = "billing"
	if code := h.call("PUT", "/api/sessions/"+id+"/deck", unknown, &e); code != 422 || !strings.Contains(e.Error, "acme/api#9") {
		t.Fatalf("unknown pr should be rejected with the valid keys: %d %q", code, e.Error)
	}

	if code := h.call("PUT", "/api/sessions/"+id+"/deck", multiDeck(snap), nil); code != 201 {
		t.Fatalf("deck import: %d", code)
	}
	if len(h.forge.reads) != 1 || !strings.HasPrefix(h.forge.reads[0], "acme/api@") {
		t.Fatalf("code block should be read from the api repository: %v", h.forge.reads)
	}
	var view struct {
		Deck         deck.Deck
		PullRequests []struct{ Key string }
		Hunks        map[string]struct{ PR string }
	}
	h.call("GET", "/api/sessions/"+id+"/view", nil, &view)
	if len(view.PullRequests) != 2 || view.Hunks[api].PR != "acme/api#9" || view.Hunks[web].PR != "acme/web#7" {
		t.Fatalf("view should label hunks by PR: %+v %+v", view.PullRequests, view.Hunks)
	}
	if got := view.Deck.Chapters[0].Slides[0].Blocks[1].PR; got != "acme/api#9" {
		t.Fatalf("code block pr should be normalised to the full key, got %q", got)
	}
}

func TestMultiSessionSendsOneReviewPerPullRequest(t *testing.T) {
	h := newHarness(t)
	id, snap := h.multiSession()
	web, api := snap.Files[0].Hunks[0].ID, snap.Related[0].Files[0].Hunks[0].ID

	var onAPI, onWeb struct{ Data struct{ ID string } }
	h.call("POST", "/api/sessions/"+id+"/comments", map[string]any{"hunkId": api, "side": "new", "startLine": 11, "endLine": 11, "body": "API?"}, &onAPI)
	h.call("POST", "/api/sessions/"+id+"/comments", map[string]any{"hunkId": web, "side": "new", "startLine": 11, "endLine": 11, "body": "Web?"}, &onWeb)

	wrong := map[string]any{"pr": "acme/web#7", "verdict": "comment", "comments": []any{map[string]string{"id": onAPI.Data.ID, "body": "API?"}}}
	if code := h.call("POST", "/api/sessions/"+id+"/review", wrong, nil); code != 400 || len(h.forge.reviews) != 0 {
		t.Fatalf("a comment on the api PR must not go into the web review: %d", code)
	}

	toAPI := map[string]any{"pr": "acme/api#9", "verdict": "comment", "comments": []any{map[string]string{"id": onAPI.Data.ID, "body": "API?"}}}
	if code := h.call("POST", "/api/sessions/"+id+"/review", toAPI, nil); code != 201 {
		t.Fatalf("api review: %d", code)
	}
	if code := h.call("POST", "/api/sessions/"+id+"/review", toAPI, nil); code != 409 {
		t.Fatalf("second api review should be refused: %d", code)
	}
	if code := h.call("POST", "/api/sessions/"+id+"/comments", map[string]any{"hunkId": api, "side": "new", "startLine": 12, "endLine": 12, "body": "late"}, nil); code != 409 {
		t.Fatalf("no new comments on a PR whose review was sent: %d", code)
	}

	toWeb := map[string]any{"pr": "acme/web#7", "verdict": "approve", "comments": []any{map[string]string{"id": onWeb.Data.ID, "body": "Web?"}}}
	if code := h.call("POST", "/api/sessions/"+id+"/review", toWeb, nil); code != 201 {
		t.Fatalf("web review should still be possible: %d", code)
	}
	if strings.Join(h.forge.reviewed, ",") != "acme/api,acme/web" || h.forge.reviews[1].Verdict != "approve" ||
		len(h.forge.reviews[0].Comments) != 1 || h.forge.reviews[0].Comments[0].Body != "API?" {
		t.Fatalf("reviews = %v %+v", h.forge.reviewed, h.forge.reviews)
	}
}
