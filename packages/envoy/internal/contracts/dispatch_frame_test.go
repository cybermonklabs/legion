package contracts

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestDispatchPayloadIsEventAgreesWithTheHostsReading(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../contracts/fixtures/dispatch-frame-verdicts.json")
	if err != nil {
		t.Fatalf("read the verdicts fixture: %v", err)
	}
	var cases []struct {
		Name    string `json:"name"`
		Payload string `json:"payload"`
		Kind    string `json:"kind"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatalf("decode the verdicts fixture: %v", err)
	}
	events := 0
	for _, c := range cases {
		if c.Kind == "event" {
			events++
		}
		if got := DispatchPayloadIsEvent([]byte(c.Payload)); got != (c.Kind == "event") {
			t.Errorf("DispatchPayloadIsEvent(%s) = %t; the host reads it as %s (%s)", c.Payload, got, c.Kind, c.Name)
		}
	}
	if len(cases) < 500 || events < 100 || events == len(cases) {
		t.Fatalf("the fixture holds %d payloads, %d of them events: it tests too little to tell the readers apart", len(cases), events)
	}
}

func TestDispatchPayloadIsEventRefusesAPrototypeKey(t *testing.T) {
	t.Parallel()
	event := `{"issue_key":"CORE-1","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1"}}`
	if !DispatchPayloadIsEvent([]byte(event)) {
		t.Fatalf("control: DispatchPayloadIsEvent(%s) = false, want true", event)
	}
	proto := `{"issue_key":"CORE-1","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1","__proto__":{"body":"PUB"}}}`
	if DispatchPayloadIsEvent([]byte(proto)) {
		t.Fatalf("DispatchPayloadIsEvent(%s) = true, want false", proto)
	}
}

func TestDispatchAttributionKeepsReadableArtifacts(t *testing.T) {
	t.Parallel()
	const hidden = `{"kind":"session","id":"foreign-writer","project":"PRIV","owner":"private-owner","act":{"session":"legion-daemon:PRIV"}}`
	const local = `{"kind":"session","id":"source-writer","project":"PUB"}`
	const person = `{"kind":"user","id":"alice"}`
	version := `{"number":7,"named":true,"summary":"Readable revision","authors":[` + hidden + `,` + local + `,` + person + `],"extra":"kept"}`
	for _, kind := range []string{"artifact.created", "artifact.version", "artifact.renamed", "artifact.removed"} {
		t.Run(kind, func(t *testing.T) {
			raw := `{"artifact":{"id":"doc","name":"Readable document","created_by":` + hidden + `,"deleted_by":` + hidden + `,"approval":{"state":"awaiting","by":` + hidden + `,"requested_by":` + hidden + `},"versions":[` + version + `]},"previous_name":"old"}`
			if kind == "artifact.version" {
				raw = `{"artifact_id":"doc","version":` + version + `,"diff":"Readable change"}`
			}
			for _, authorized := range []bool{false, true} {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(raw), &fields); err != nil {
					t.Fatal(err)
				}
				projection := ProjectableDispatchEvent(kind)
				projected, err := projection.Apply(fields, "PUB", func(project string) bool {
					return project == "PUB" || authorized
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if authorized {
					if projected != nil {
						t.Fatalf("authorized artifact changed: %s", projected)
					}
					continue
				}
				if projected == nil {
					t.Fatal("readable artifact retained private attribution")
				}
				var result struct {
					Artifact struct {
						ID        string         `json:"id"`
						Name      string         `json:"name"`
						CreatedBy map[string]any `json:"created_by"`
						DeletedBy map[string]any `json:"deleted_by"`
						Approval  struct {
							By          map[string]any `json:"by"`
							RequestedBy map[string]any `json:"requested_by"`
						} `json:"approval"`
						Versions []struct {
							Number  int              `json:"number"`
							Authors []map[string]any `json:"authors"`
							Extra   string           `json:"extra"`
						} `json:"versions"`
					} `json:"artifact"`
					Version struct {
						Number  int              `json:"number"`
						Authors []map[string]any `json:"authors"`
						Extra   string           `json:"extra"`
					} `json:"version"`
					Diff     string `json:"diff"`
					Previous string `json:"previous_name"`
				}
				if err := json.Unmarshal(projected, &result); err != nil {
					t.Fatal(err)
				}
				number, authors, extra := result.Version.Number, result.Version.Authors, result.Version.Extra
				if kind != "artifact.version" {
					if result.Artifact.ID != "doc" || result.Artifact.Name != "Readable document" || result.Previous != "old" ||
						!reflect.DeepEqual(result.Artifact.CreatedBy, map[string]any{"kind": "system", "id": "dispatch"}) || len(result.Artifact.Versions) != 1 {
						t.Fatalf("artifact identity or creator projection: %s", projected)
					}
					for _, actor := range []map[string]any{result.Artifact.DeletedBy, result.Artifact.Approval.By, result.Artifact.Approval.RequestedBy} {
						if !reflect.DeepEqual(actor, map[string]any{"kind": "system", "id": "dispatch"}) {
							t.Errorf("snapshot retained hidden attribution: %s", projected)
						}
					}
					number, authors, extra = result.Artifact.Versions[0].Number, result.Artifact.Versions[0].Authors, result.Artifact.Versions[0].Extra
				} else if result.Diff != "Readable change" {
					t.Fatalf("version lost its change: %s", projected)
				}
				if number != 7 || extra != "kept" || !reflect.DeepEqual(authors, []map[string]any{
					{"kind": "session", "id": "source-writer", "project": "PUB"}, {"kind": "user", "id": "alice"},
				}) {
					t.Fatalf("version membership or visible authors changed: %s", projected)
				}
				if strings.Contains(string(projected), "PRIV") || strings.Contains(string(projected), "foreign-writer") || strings.Contains(string(projected), "private-owner") {
					t.Fatalf("private attribution survived: %s", projected)
				}
			}
		})
	}
}

func TestDispatchWorkflowActorUsesStoredAttribution(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		actor  DispatchWorkflowActor
		source string
		hidden bool
	}{
		{"foreign writer", DispatchWorkflowActor{Kind: "session", ID: "writer", Project: "PRIV"}, "PUB", true},
		{"source writer", DispatchWorkflowActor{Kind: "session", ID: "writer", Project: "PUB"}, "PUB", false},
		{"source writer without listed grant", DispatchWorkflowActor{Kind: "session", Project: "PRIV"}, "PRIV", false},
		{"legacy daemon", DispatchWorkflowActor{Kind: "session", ID: "legion-daemon:PRIV"}, "PUB", true},
		{"delegated daemon", DispatchWorkflowActor{Kind: "session", ID: "writer", Project: "PUB", ActingSession: "legion-daemon:PRIV"}, "PUB", true},
		{"person", DispatchWorkflowActor{Kind: "user", ID: "alice"}, "PUB", false},
		{"unplaced", DispatchWorkflowActor{Kind: "session", ID: "writer"}, "PUB", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.actor.HiddenFrom(row.source, func(project string) bool { return project == "PUB" }); got != row.hidden {
				t.Fatalf("hidden=%t, want %t", got, row.hidden)
			}
			if row.actor.HiddenFrom(row.source, func(string) bool { return true }) {
				t.Fatal("authorized reader lost attribution")
			}
		})
	}
}

func TestDispatchPlanProjectionKeepsVisibleTaskInputs(t *testing.T) {
	t.Parallel()
	raw := `{"issue":"PUB-1","tasks":[{"id":"work","child_issue":"PRIV-2","steps":["implementer"],"needs":["local","private","dispatch://PRIV-2/artifact/plan#b-work","PUB-2/artifact/plan#b-work"],"qualified_needs":[{"issue":"PRIV-2","reference":"private"},{"issue":"PUB-2","reference":"local"}],"dependency_inputs":[{"issue":"PRIV-2","value":"hidden"},{"issue":"PUB-2","value":"visible"}],"extra":"kept"}]}`
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	projected, err := ProjectableDispatchEvent("plan.recorded").Apply(fields, "PUB", func(project string) bool { return project == "PUB" }, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(projected, &got); err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(`{"issue":"PUB-1","tasks":[{"id":"work","steps":["implementer"],"needs":["local","PUB-2/artifact/plan#b-work"],"qualified_needs":[{"issue":"PUB-2","reference":"local"}],"dependency_inputs":[{"issue":"PUB-2","value":"visible"}],"extra":"kept"}]}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plan projection=%s", projected)
	}
	for _, invalid := range []string{`{"tasks":"not-a-list"}`, `{"tasks":[{"qualified_needs":[{"issue":"invalid","reference":"x"}]}]}`} {
		if err := json.Unmarshal([]byte(invalid), &fields); err != nil {
			t.Fatal(err)
		}
		if _, err := ProjectableDispatchEvent("plan.recorded").Apply(fields, "PUB", func(string) bool { return true }, nil); err == nil {
			t.Fatalf("invalid plan target was accepted: %s", invalid)
		}
	}
}

func TestArtifactEventProjectionKeepsVisibleReferencesWithoutHiddenAuthors(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"artifact.created", "artifact.version"} {
		t.Run(kind, func(t *testing.T) {
			var payload map[string]json.RawMessage
			if err := json.Unmarshal([]byte(`{"artifact":{"id":"doc","created_by":{"kind":"user","id":"alice"},"versions":[]},"version":{"number":1,"authors":[{"kind":"user","id":"alice"}]},"references_changed":[{"kind":"issue","id":"PRIV-1"},{"kind":"issue","id":"PUB-1"}]}`), &payload); err != nil {
				t.Fatal(err)
			}
			projected, err := ProjectableDispatchEvent(kind).Apply(payload, "PUB", func(project string) bool { return project == "PUB" }, nil)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				References []struct {
					ID string `json:"id"`
				} `json:"references_changed"`
			}
			if err := json.Unmarshal(projected, &got); err != nil {
				t.Fatal(err)
			}
			if len(got.References) != 1 || got.References[0].ID != "PUB-1" {
				t.Fatalf("artifact reference projection=%s", projected)
			}
		})
	}
	var malformed map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`{"version":{"authors":"not-an-array"}}`), &malformed); err != nil {
		t.Fatal(err)
	}
	if _, err := ProjectableDispatchEvent("artifact.version").Apply(malformed, "PUB", func(string) bool { return true }, nil); err == nil {
		t.Fatal("malformed version attribution was accepted")
	}
}

func TestArtifactReviewEventsProjectPrivateSessionActors(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"artifact.approved", "artifact.changes_requested"} {
		for _, authorized := range []bool{false, true} {
			raw := `{"artifact_id":"doc","version":2,"kind":"plan_review","reason":"Readable review","actor":{"kind":"session","id":"private-reviewer","project":"PRIV","owner":"private-owner"},"parent_issue_key":"PRIV-1"}`
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(raw), &fields); err != nil {
				t.Fatal(err)
			}
			projected, err := ProjectableDispatchEvent(kind).Apply(fields, "PUB", func(project string) bool {
				return authorized || project == "PUB"
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if authorized {
				if projected != nil {
					t.Fatalf("authorized review changed: %s", projected)
				}
				continue
			}
			var got struct {
				Artifact string         `json:"artifact_id"`
				Version  int            `json:"version"`
				Reason   string         `json:"reason"`
				Parent   *string        `json:"parent_issue_key"`
				Actor    map[string]any `json:"actor"`
			}
			if err := json.Unmarshal(projected, &got); err != nil {
				t.Fatal(err)
			}
			if got.Artifact != "doc" || got.Version != 2 || got.Reason != "Readable review" || got.Parent != nil ||
				!reflect.DeepEqual(got.Actor, map[string]any{"kind": "system", "id": "dispatch"}) {
				t.Fatalf("review projection=%s", projected)
			}
		}
	}
}

func TestRetiredDocumentProjectsItsSupersededPrivateReviewer(t *testing.T) {
	t.Parallel()
	const raw = `{"artifact_id":"doc","reason":"Readable retirement","superseded_approval":{"review_id":"review","approved_version":2,"approved_by":{"kind":"session","id":"private-reviewer","project":"PRIV","owner":"private-owner"}}}`
	for _, authorized := range []bool{false, true} {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			t.Fatal(err)
		}
		projected, err := ProjectableDispatchEvent("document.retired").Apply(fields, "PUB", func(project string) bool {
			return authorized || project == "PUB"
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if authorized {
			if projected != nil {
				t.Fatalf("authorized retirement changed: %s", projected)
			}
			continue
		}
		var got struct {
			Artifact   string `json:"artifact_id"`
			Reason     string `json:"reason"`
			Superseded struct {
				Review  string         `json:"review_id"`
				Version int            `json:"approved_version"`
				Actor   map[string]any `json:"approved_by"`
			} `json:"superseded_approval"`
		}
		if err := json.Unmarshal(projected, &got); err != nil {
			t.Fatal(err)
		}
		if got.Artifact != "doc" || got.Reason != "Readable retirement" || got.Superseded.Review != "review" ||
			got.Superseded.Version != 2 || !reflect.DeepEqual(got.Superseded.Actor, map[string]any{"kind": "system", "id": "dispatch"}) {
			t.Fatalf("retirement projection=%s", projected)
		}
	}
}

func TestApprovalAskEventsProjectOnlyTheirPrivateRequester(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.handed_back", "ask.asked_of", "ask.anchor_refreshed"} {
		for _, approval := range []bool{false, true} {
			for _, authorized := range []bool{false, true} {
				askKind := "question"
				if approval {
					askKind = "approval"
				}
				raw := `{"id":"ask","kind":"` + askKind + `","question":"Readable request","author":{"kind":"session","id":"private-requester","project":"PRIV","owner":"private-owner","act":{"session":"legion-daemon:PRIV"}}}`
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(raw), &fields); err != nil {
					t.Fatal(err)
				}
				projection := ProjectableDispatchEvent(kind)
				projected, err := projection.Apply(fields, "PUB", func(project string) bool { return authorized || project == "PUB" }, nil)
				if err != nil {
					t.Fatal(err)
				}
				if !approval || authorized {
					if projected != nil {
						t.Fatalf("nonhidden ask changed: kind=%s approval=%t authorized=%t: %s", kind, approval, authorized, projected)
					}
					continue
				}
				var got struct {
					ID       string         `json:"id"`
					Question string         `json:"question"`
					Author   map[string]any `json:"author"`
				}
				if err := json.Unmarshal(projected, &got); err != nil {
					t.Fatal(err)
				}
				if got.ID != "ask" || got.Question != "Readable request" || !reflect.DeepEqual(got.Author, map[string]any{"kind": "system", "id": "dispatch"}) {
					t.Fatalf("approval ask projection=%s", projected)
				}
			}
		}
	}
}

func TestFollowerEventsProjectTheirRecordedActorWithoutAskKind(t *testing.T) {
	t.Parallel()
	for _, eventType := range []string{"ask.follower_added", "ask.follower_removed"} {
		t.Run(eventType, func(t *testing.T) {
			for _, askKind := range []string{"", "question", "approval"} {
				t.Run("kind="+askKind, func(t *testing.T) {
					for _, row := range []struct {
						name   string
						by     string
						target string
						hidden bool
						omit   bool
					}{
						{"recorded self", `{"kind":"session","id":"private-renewer","project":"PRIV","owner":"private-owner"}`, "private-renewer", true, true},
						{"different follower", `{"kind":"session","id":"private-renewer","project":"PRIV"}`, "another-follower", true, false},
						{"legacy daemon", `{"kind":"session","id":"legion-daemon:PRIV"}`, "legion-daemon:PRIV", true, true},
						{"delegated session", `{"kind":"session","id":"private-renewer","project":"PUB","act":{"session":"legion-daemon:PRIV"}}`, "private-renewer", true, true},
						{"unplaced session", `{"kind":"session","id":"unplaced"}`, "unplaced", false, false},
						{"user acting session", `{"kind":"user","id":"person","project":"PRIV","act":{"session":"legion-daemon:PRIV"}}`, "another-follower", false, false},
						{"user adding daemon", `{"kind":"user","id":"person"}`, "legion-daemon:PRIV", false, true},
						{"user adding source daemon", `{"kind":"user","id":"person"}`, "legion-daemon:PUB", false, false},
						{"private actor adding daemon", `{"kind":"session","id":"private-renewer","project":"PRIV"}`, "legion-daemon:PRIV", true, true},
					} {
						t.Run(row.name, func(t *testing.T) {
							for _, authorized := range []bool{false, true} {
								raw := `{"ask_id":"ask","session_id":"` + row.target + `","by":` + row.by +
									`,"detail":"Readable detail","author":{"kind":"session","id":"private-author","project":"PRIV"},"edited_by":{"kind":"session","id":"private-editor","project":"PRIV"},"ask_sessions":["private-recipient"]}`
								var fields map[string]json.RawMessage
								if err := json.Unmarshal([]byte(raw), &fields); err != nil {
									t.Fatal(err)
								}
								if askKind != "" {
									fields["kind"], _ = json.Marshal(askKind)
								}
								before, err := json.Marshal(fields)
								if err != nil {
									t.Fatal(err)
								}
								projection := ProjectableDispatchEvent(eventType)
								if !projection.ActorScoped(fields) || !projection.NeedsPayload() {
									t.Fatal("follower attribution requires no ask discriminator")
								}
								projected, err := projection.Apply(fields, "PUB", func(project string) bool {
									return authorized || project == "PUB"
								}, nil)
								if err != nil {
									t.Fatal(err)
								}
								changed := !authorized && (row.hidden || row.omit)
								if (projected != nil) != changed {
									t.Fatalf("authorized=%t projection=%s want changed=%t", authorized, projected, changed)
								}
								var want map[string]json.RawMessage
								if err := json.Unmarshal(before, &want); err != nil {
									t.Fatal(err)
								}
								if !authorized && row.hidden {
									want["by"] = json.RawMessage(`{"kind":"system","id":"dispatch"}`)
								}
								if !authorized && row.omit {
									delete(want, "session_id")
								}
								wantJSON, err := json.Marshal(want)
								if err != nil {
									t.Fatal(err)
								}
								got, err := json.Marshal(fields)
								if err != nil {
									t.Fatal(err)
								}
								if string(got) != string(wantJSON) || projected != nil && string(projected) != string(wantJSON) {
									t.Fatalf("follower projection=%s want=%s", got, wantJSON)
								}
							}
						})
					}
				})
			}
		})
	}
}

func TestFollowerEventProjectionRejectsMalformedBy(t *testing.T) {
	t.Parallel()
	for _, eventType := range []string{"ask.follower_added", "ask.follower_removed"} {
		fields := map[string]json.RawMessage{"by": json.RawMessage(`{"kind":"session","project":[]}`)}
		if _, err := ProjectableDispatchEvent(eventType).Apply(fields, "PUB", func(string) bool { return false }, nil); err == nil {
			t.Fatalf("%s accepted malformed follower attribution", eventType)
		}
	}
}

func TestApprovalCommentFollowerCopiesKeepVisibleAndUnknownActors(t *testing.T) {
	t.Parallel()
	raw := `{"id":"reply","ask_id":"approval","body":"Readable reply","ask_sessions":["private-renewer","public-follower","unknown-follower","other-target"],"approval_followers":{"private-renewer":{"kind":"session","id":"private-renewer","project":"PRIV"},"public-follower":{"kind":"user","id":"person"},"unknown-follower":{},"other-target":{"kind":"session","id":"private-renewer","project":"PRIV"}}}`
	for _, authorized := range []bool{false, true} {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			t.Fatal(err)
		}
		projected, err := ProjectableDispatchEvent("comment.created").Apply(fields, "PUB", func(project string) bool {
			return authorized || project == "PUB"
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			ID       string   `json:"id"`
			Body     string   `json:"body"`
			Sessions []string `json:"ask_sessions"`
		}
		if err := json.Unmarshal(projected, &got); err != nil {
			t.Fatal(err)
		}
		want := []string{"public-follower", "unknown-follower", "other-target"}
		if authorized {
			want = []string{"private-renewer", "public-follower", "unknown-follower", "other-target"}
		}
		if got.ID != "reply" || got.Body != "Readable reply" || !reflect.DeepEqual(got.Sessions, want) ||
			strings.Contains(string(projected), "approval_followers") || !authorized && strings.Contains(string(projected), "private-renewer") {
			t.Fatalf("approval reply recipients projection=%s want=%v", projected, want)
		}
	}
}
