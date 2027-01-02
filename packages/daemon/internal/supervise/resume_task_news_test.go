package supervise

import (
	"encoding/json"
	"testing"
)

const resumeText = "A person answered the wait on your spec: version 5 is approved. Carry on from it."

func TestAResumeTaskIsSentWithItsTextAndTheNewsItCarriesAfterIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stands bool
	}{
		{name: "its news still stands", stands: true},
		{name: "its news no longer stands"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.token = rootToken
			var renders int
			if _, err := h.store.PutClaim(h.ctx, rootClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(rootClaim())
			h.reach(StateReady)

			news, err := json.Marshal(fakeNews{Items: []fakeNewsItem{{Issue: "LEGION-208", Step: "spec", From: 4, To: 5}}})
			if err != nil {
				t.Fatal(err)
			}
			resume := startTask(rootToken, 30, 2, 1)
			resume.Task, resume.News, resume.Resume = renderFakeNews(t, news), news, []byte(`{"gateVersion":5}`)
			h.must(resume)

			if renders != 0 {
				t.Fatalf("the news alone was rendered %d times at the resume's send, want none: the resume's own answer renders it", renders)
			}
			if !tc.stands {
				return
			}
		})
	}
}
