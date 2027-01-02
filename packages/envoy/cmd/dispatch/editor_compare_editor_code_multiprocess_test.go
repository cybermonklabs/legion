//go:build editorengine && multiprocess && testhooks

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

func TestTheCommandComparesADatabaseWithTheEditorsOwnCode(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	pair := newPair(t)
	server := pair.startProcess(t, map[string]string{editorCodeSetting: "off"})
	server.waitHealthy(t)
	project := uniqueProjectKey(t, "CMP")
	server.createProject(t, project, "Compared")
	issue, _ := server.createIssueIn(t, project, "Compared", "# One\n\nsome **bold** words and [a link](https://a.test/b)\n\n- a\n- b\n")
	if _, err := server.tryCall(http.MethodPost, "/api/v1/issues/"+issue+"/comments", `{"body":"one\n\n> two"}`, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	command := dispatchCommand(t, cmdtest.Build(t, "envoy-dispatch", serverTag), nil,
		"compare-editor-code", "--database-url", pair.databaseURL(t), "--small-texts", "1")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("compare-editor-code: %v\n%s\n%s", err, stderr.String(), stdout.String())
	}
	found := map[string]json.RawMessage{}
	for lines := json.NewDecoder(&stdout); lines.More(); {
		var line struct {
			Part  string          `json:"part"`
			Found json.RawMessage `json:"found"`
		}
		if err := lines.Decode(&line); err != nil {
			t.Fatal(err)
		}
		found[line.Part] = line.Found
	}
	var documents struct{ Texts, Written int }
	if err := json.Unmarshal(found["documents"], &documents); err != nil || documents.Texts != 1 || documents.Written != 1 {
		t.Errorf("the documents: %s (%v), want one that both copies wrote", found["documents"], err)
	}
	if string(found["control"]) != `{"twoCopies":true,"readAlike":true,"plantedSeen":true}` {
		t.Errorf("the control: %s, want that both copies are there and that the comparison sees a planted difference", found["control"])
	}
}
