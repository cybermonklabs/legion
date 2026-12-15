package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A browser peer can give an ordinary check ci_repo, which no write path creates yet: the room
// takes the update, and a real Dispatch process's settlement holds the check to the rule every
// earlier release holds, that a check carrying ci_repo carries ci_check. It deletes that ci_repo
// from the version it writes, the results serve the check without one, and one block.invalid
// names the block and the rule (twobuild_ci_repo_test.go runs the same write through both builds
// of a roll).
func TestSettlementDeletesTheCIRepoOfAnOrdinaryCheckABrowserPeerWrote(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)

	database := storetest.Open(t)
	process := startDispatchProcessWithSettleDelay(t, database.Pool.Config().ConnString(), 150*time.Millisecond)
	process.waitHealthy(t)
	process.createProject(t, "ACME", "Acme")
	key, _ := process.createIssueIn(t, "ACME", "Ordinary repository scope settlement", "Ship it.")

	uploadBody, err := json.Marshal(map[string]string{
		"name":    "verification.md",
		"content": ":::check{#c-ordinary run=\"Read the source head.\"}\nThe source head is checked.\n:::\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", string(uploadBody), http.StatusCreated)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(raw, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("decode uploaded verification.md %s: %v", raw, err)
	}
	artifactID := uploaded.Artifact.ID
	waitForSettlementOwed(t, database, artifactID, false)
	_, initialMarkdown, _ := latestVersion(t, database, artifactID)

	// The live browser peer adds ci_repo to the ordinary check, and a paragraph, so settlement
	// writes version 2 whatever it repairs.
	editor := process.openEditor(t, artifactID, initialMarkdown)
	defer editor.Close()
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	var editErr error
	if _, err := editor.Send(func(txn *crdt.Transaction) {
		found := false
		for _, child := range fragment.Children() {
			if element, ok := child.(*crdt.YXmlElement); ok && element.NodeName == "check" {
				element.SetAttributeValue(txn, "ci_repo", "acme/legion")
				found = true
				break
			}
		}
		if !found {
			editErr = errors.New("live document holds no check element")
			return
		}
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(txn, len(fragment.Children()), paragraph)
		text := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, text)
		text.Insert(txn, 0, "Settled.", nil)
	}); err != nil || editErr != nil {
		t.Fatalf("browser peer ordinary ci_repo edit: %v %v", err, editErr)
	}

	var settledVersion int
	var settledMarkdown string
	testwait.Until(t, "settlement to write version 2 after the browser edit", func() (string, bool) {
		number, md, _ := latestVersion(t, database, artifactID)
		settledVersion, settledMarkdown = number, md
		return fmt.Sprintf("version %d", number), number >= 2 && strings.Contains(md, "Settled.")
	})
	waitForSettlementOwed(t, database, artifactID, false)

	if strings.Contains(settledMarkdown, "ci_repo=") {
		t.Errorf("settled version %d kept the ci_repo of a check carrying no ci_check:\n%s", settledVersion, settledMarkdown)
	}

	resultsRaw := process.call(t, http.MethodGet, "/api/v1/issues/"+key+"/results", "", http.StatusOK)
	var results struct {
		Checks []struct {
			BlockID string          `json:"block_id"`
			CICheck string          `json:"ci_check"`
			CIRepo  string          `json:"ci_repo"`
			CI      json.RawMessage `json:"ci"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(resultsRaw, &results); err != nil {
		t.Fatalf("decode results %s: %v", resultsRaw, err)
	}
	foundCheck := false
	for _, check := range results.Checks {
		if check.BlockID != "c-ordinary" {
			continue
		}
		foundCheck = true
		if check.CIRepo != "" || check.CICheck != "" || len(check.CI) != 0 {
			t.Errorf("c-ordinary read back %+v, want neither ci_repo nor ci_check nor derived ci", check)
		}
	}
	if !foundCheck {
		t.Fatalf("results for %s hold no check c-ordinary: %s", key, resultsRaw)
	}

	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(payload->>'block_id', '') || ': ' || coalesce(payload->>'reason', '')
		from events where issue_key = $1 and type = 'block.invalid' order by seq`, key)
	if err != nil {
		t.Fatalf("read block.invalid events: %v", err)
	}
	defer rows.Close()
	var invalid []string
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatalf("scan block.invalid event: %v", err)
		}
		invalid = append(invalid, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate block.invalid events: %v", err)
	}
	const want = "c-ordinary: ci_repo names the repository whose CI runs ci_check, so a check carrying ci_repo carries ci_check"
	if len(invalid) != 1 || invalid[0] != want {
		t.Errorf("settlement posted block.invalid %q, want one, %q", invalid, want)
	}
}
