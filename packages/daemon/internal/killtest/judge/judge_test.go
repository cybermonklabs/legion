package judge_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/killtest/judge"
)

const (
	person  = `{"type":"user","uuid":"p1","origin":{"kind":"human"},"message":{"role":"user","content":[{"type":"text","text":"A task waits. Message 1"}]}}`
	again   = `{"type":"user","uuid":"p2","origin":{"kind":"human"},"message":{"role":"user","content":[{"type":"text","text":"Your last turn was interrupted."}]}}`
	pointer = `{"type":"user","uuid":"p3","origin":{"kind":"human"},"message":{"role":"user","content":[{"type":"text","text":"A message for you is above. Its ID is ` + "`m1`" + `."}]}}`
	says    = `{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"text","text":"A task waits. Message 1"}]}}`
	given   = `{"type":"attachment","uuid":"q1","attachment":{"type":"queued_command","prompt":[{"type":"text","text":"A task waits. Message 1"}],"origin":{"kind":"human"}}}`
)

func good() map[string]string {
	return map[string]string{
		"attempts.json": `[{"attempt":"a1"}]`,
		"launches.json": `[
			{"issue":"KILL-1","attempt":"a1","launch":1,"session":"s1","retired":true},
			{"issue":"KILL-1","attempt":"a1","launch":2,"session":"s1","retired":false}]`,
		"reports.json":              `[{"attempt":"a1","launch":2,"receipt":"r1"}]`,
		"journal.json":              `{"v":1,"conversation":{"id":"s1","cwd":"/work"},"ended":{"s1":2},"ends":[{"turn":"t2","number":2,"conversation":"s1","run":"g2","reason":"completed","saved":["k1"]}]}`,
		"journals/at-the-kill.json": `{"v":1,"run":"g1","conversation":{"id":"s1","cwd":"/work"},"open":{"id":"t1","conversation":"s1","run":"g1"}}`,
		"conversations/s1.jsonl":    person + "\n" + again + "\n" + says + "\n",
		"work.jsonl":                `{"attempt":"a1","launch":2}` + "\n",
		"ends.json": `[
			{"session":"s1","generation":1,"turn":"t1","number":1,"reason":"interrupted"},
			{"session":"s1","generation":2,"turn":"t2","number":2,"reason":"completed"}]`,
		"messages.json":  `[{"session":"s1","id":"m1","text":"A task waits. Message 1","turn":"t1","proof":"turn"}]`,
		"notices.json":   `[]`,
		"processes.json": `{"before":{"pid":10,"started":"77"},"after":{"pid":10,"started":"77"}}`,
	}
}

func judged(t *testing.T, records map[string]string) judge.Verdict {
	t.Helper()
	dir := t.TempDir()
	for name, content := range records {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	verdict, err := judge.Judge(dir)
	if err != nil {
		t.Fatal(err)
	}
	return verdict
}

func current(records map[string]string) {
	records["reports.json"] = `[]`
}

func TestGoodRecordsHaveNoFinding(t *testing.T) {
	t.Parallel()
	verdict := judged(t, good())
	if len(verdict.Findings) != 0 || len(verdict.NotJudged) != 0 {
		t.Fatalf("good records gave %+v", verdict)
	}
}

func TestEachBadRecordBreaksItsRuleAlone(t *testing.T) {
	t.Parallel()
	for name, bad := range map[string]struct {
		rule  judge.Rule
		says  string
		alter func(map[string]string)
	}{
		"two reports of one attempt": {judge.TaskOnce, "2 reports", func(r map[string]string) {
			r["reports.json"] = `[{"attempt":"a1","launch":1,"receipt":"r0"},{"attempt":"a1","launch":2,"receipt":"r1"}]`
		}},
		"no report, and the notice will start it": {judge.TaskOnce, "0 reports", func(r map[string]string) {
			current(r)
			r["notices.json"] = `[{"session":"s1","attempt":"a1","launch":2}]`
		}},
		"the work was done twice": {judge.TaskOnce, "work 2 times", func(r map[string]string) {
			r["work.jsonl"] += `{"attempt":"a1","launch":1}` + "\n"
		}},
		"the work was never done": {judge.TaskOnce, "work 0 times", func(r map[string]string) {
			r["work.jsonl"] = ""
		}},
		"work of an attempt that Dispatch does not know": {judge.TaskOnce, "a9", func(r map[string]string) {
			r["work.jsonl"] += `{"attempt":"a9","launch":1}` + "\n"
		}},
		"a refused report that Dispatch does not have": {judge.TaskOnce, "answered with the status 403 (RUN_REPORT_FORBIDDEN)", func(r map[string]string) {
			r["saved/k4.json"] = `{"v":1,"key":"k4","kind":"report","attempt":"a1","launch":1}`
			r["saved/k4.answer.json"] = `{"status":403,"body":"{\"code\":\"RUN_REPORT_FORBIDDEN\"}","at":"2026-12-29T12:00:00Z"}`
		}},
		"a report that Dispatch took and does not count": {judge.TaskOnce, "answered with the status 200 (historical)", func(r map[string]string) {
			current(r)
			r["notices.json"] = `[{"session":"s1","attempt":"a1","launch":2}]`
			r["saved/k6.json"] = `{"v":1,"key":"k6","kind":"report","attempt":"a1","launch":1}`
			r["saved/k6.answer.json"] = `{"status":200,"body":"{\"status\":\"historical\"}","at":"2026-12-29T12:00:00Z"}`
		}},
		"a report that Dispatch keeps as history beside one that counts": {judge.TaskOnce, "the saved report k7", func(r map[string]string) {
			r["saved/k7.json"] = `{"v":1,"key":"k7","kind":"report","attempt":"a1","launch":2}`
			r["saved/k7.answer.json"] = `{"status":200,"body":"{\"status\":\"historical\"}","at":"2026-12-29T12:00:00Z"}`
		}},
		"a report that never goes out": {judge.TaskOnce, "the saved report k5 has no final answer", func(r map[string]string) {
			r["saved/k5.json"] = `{"v":1,"key":"k5","kind":"report","attempt":"a1","launch":2}`
		}},
		"a message with no turn and no reason": {judge.MessageOnce, "neither a turn nor a reason", func(r map[string]string) {
			r["messages.json"] = `[{"session":"s1","id":"m1","text":"A task waits. Message 1"}]`
			r["conversations/s1.jsonl"] = again + "\n"
		}},
		"a message with a turn and a reason": {judge.MessageOnce, "both", func(r map[string]string) {
			r["messages.json"] = `[{"session":"s1","id":"m1","text":"A task waits. Message 1","turn":"t1","proof":"turn","refused":"stopped"}]`
		}},
		"a message that the conversation shows twice": {judge.MessageOnce, "2 turns", func(r map[string]string) {
			r["conversations/s1.jsonl"] += person + "\n"
		}},
		"a message that got a second turn by a pointer": {judge.MessageOnce, "2 turns", func(r map[string]string) {
			r["conversations/s1.jsonl"] += pointer + "\n"
		}},
		"a confirmed message that no conversation shows": {judge.MessageOnce, "0 turns", func(r map[string]string) {
			r["conversations/s1.jsonl"] = again + "\n"
		}},
		"a message whose turn nobody knows": {judge.MessageOnce, "t9", func(r map[string]string) {
			r["messages.json"] = `[{"session":"s1","id":"m1","text":"A task waits. Message 1","turn":"t9","proof":"turn"}]`
		}},
		"another process": {judge.SameProcess, "pid 11", func(r map[string]string) {
			r["processes.json"] = `{"before":{"pid":10,"started":"77"},"after":{"pid":11,"started":"99"}}`
		}},
		"the same pid of another process": {judge.SameProcess, "99", func(r map[string]string) {
			r["processes.json"] = `{"before":{"pid":10,"started":"77"},"after":{"pid":10,"started":"99"}}`
		}},
		"no process": {judge.SameProcess, "no process", func(r map[string]string) {
			r["processes.json"] = `{"before":{"pid":10,"started":"77"}}`
		}},
		"an end that the daemon lacks": {judge.EndsInOrder, "has 1 of 2", func(r map[string]string) {
			r["ends.json"] = `[{"session":"s1","generation":1,"turn":"t1","number":1,"reason":"interrupted"}]`
		}},
		"an end that the daemon has twice": {judge.EndsInOrder, "twice", func(r map[string]string) {
			r["ends.json"] = `[{"session":"s1","generation":1,"turn":"t1","number":1,"reason":"interrupted"},{"session":"s1","generation":1,"turn":"t1","number":1,"reason":"interrupted"},{"session":"s1","generation":2,"turn":"t2","number":2,"reason":"completed"}]`
		}},
		"ends in another order": {judge.EndsInOrder, "number 2 where 1 is next", func(r map[string]string) {
			r["ends.json"] = `[{"session":"s1","generation":2,"turn":"t2","number":2,"reason":"completed"},{"session":"s1","generation":1,"turn":"t1","number":1,"reason":"interrupted"}]`
		}},
		"an end under the run that sent it": {judge.EndsInOrder, "generation g2, and it ran in g1", func(r map[string]string) {
			r["ends.json"] = strings.Replace(r["ends.json"], `"generation":1`, `"generation":2`, 1)
		}},
		"an end with another reason": {judge.EndsInOrder, "as completed, and it ended as interrupted", func(r map[string]string) {
			r["journals/later.json"] = `{"v":1,"ends":[{"turn":"t1","number":1,"conversation":"s1","run":"g1","reason":"interrupted"}]}`
			r["ends.json"] = strings.Replace(r["ends.json"], "interrupted", "completed", 1)
		}},
		"an end that the daemon refused": {judge.EndsInOrder, "refused", func(r map[string]string) {
			r["refused-ends.json"] = `[{"session":"","generation":2,"turn":"t1","number":1,"why":"no session"}]`
		}},
		"a session of which the daemon has no end": {judge.EndsInOrder, "has 0 of 2", func(r map[string]string) {
			r["journal.json"] = strings.Replace(r["journal.json"], `"ended":{"s1":2}`, `"ended":{"s0":2,"s1":2}`, 1)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			records := good()
			bad.alter(records)
			found := judged(t, records).Findings
			if len(found) == 0 {
				t.Fatal("the judge found nothing")
			}
			for _, finding := range found {
				if finding.Rule != bad.rule {
					t.Errorf("the judge also broke %s: %s", finding.Rule, finding.Text)
				}
			}
			if !slices.ContainsFunc(found, func(f judge.Finding) bool { return strings.Contains(f.Text, bad.says) }) {
				t.Errorf("the findings %+v do not say %q", found, bad.says)
			}
		})
	}
}

func TestAWorkerWithACurrentTaskNeedsSomethingStoredThatStartsIt(t *testing.T) {
	t.Parallel()
	const conversation = `{"v":1,"conversation":{"id":"s1","cwd":"/work"},"ended":{"s1":2},`
	for name, c := range map[string]struct {
		alter func(map[string]string)
		held  string
	}{
		"idle with nothing stored": {func(map[string]string) {}, ""},
		"in a turn": {func(r map[string]string) {
			r["journal.json"] = strings.Replace(r["journal.json"], `"ended"`, `"open":{"id":"t3","conversation":"s1"},"ended"`, 1)
		}, "in the turn t3"},
		"the journal owes a turn": {func(r map[string]string) {
			r["journal.json"] = conversation + `"ends":[{"turn":"t2","number":2,"conversation":"s1","reason":"interrupted"}]}`
		}, "the journal owes a turn"},
		"an interrupted turn that saved its report owes none": {func(r map[string]string) {
			r["journal.json"] = conversation + `"ends":[{"turn":"t2","number":2,"conversation":"s1","reason":"interrupted","saved":["k1"]}]}`
		}, ""},
		"an interrupted turn of an earlier conversation owes none": {func(r map[string]string) {
			r["journal.json"] = conversation + `"ends":[{"turn":"t0","number":1,"conversation":"s0","reason":"interrupted"}]}`
		}, ""},
		"the launcher tries again": {func(r map[string]string) {
			r["journal.json"] = conversation + `"ends":[{"turn":"t2","number":2,"conversation":"s1","reason":"failed","next_try":"2026-12-29T12:01:00Z"}]}`
		}, "the launcher tries again"},
		"a failed turn at its limit": {func(r map[string]string) {
			r["journal.json"] = conversation + `"ends":[{"turn":"t2","number":2,"conversation":"s1","reason":"failed"}]}`
		}, ""},
		"the daemon's notice": {func(r map[string]string) {
			r["notices.json"] = `[{"session":"s1","attempt":"a1","launch":2}]`
		}, "the daemon's notice"},
		"a notice for a conversation that is gone": {func(r map[string]string) {
			r["journal.json"] = `{"v":1,"conversation":{"id":"s9","cwd":"/work"},"ended":{"s1":2},"ends":[]}`
			r["notices.json"] = `[{"session":"s1","attempt":"a1","launch":2}]`
		}, ""},
		"a message for a conversation that is gone": {func(r map[string]string) {
			r["journal.json"] = `{"v":1,"conversation":{"id":"s9","cwd":"/work"},"ended":{"s1":2},"ends":[]}`
			r["messages.json"] = `[{"session":"s1","id":"m1","text":"A task waits. Message 1","turn":"t1","proof":"turn"},{"session":"s1","id":"m2","text":"Message 2"}]`
		}, ""},
		"a notice of an earlier launch": {func(r map[string]string) {
			r["notices.json"] = `[{"session":"s1","attempt":"a1","launch":1}]`
		}, ""},
		"a saved wait": {func(r map[string]string) {
			r["saved/k2.json"] = `{"v":1,"key":"k2","kind":"wait","attempt":"a1","launch":2}`
		}, "the saved wait k2"},
		"a saved report without an answer": {func(r map[string]string) {
			r["saved/k3.json"] = `{"v":1,"key":"k3","kind":"report","attempt":"a1","launch":2}`
		}, "the saved report k3"},
		"a saved report with its answer": {func(r map[string]string) {
			r["saved/k3.json"] = `{"v":1,"key":"k3","kind":"report","attempt":"a1","launch":2}`
			r["saved/k3.answer.json"] = `{"status":409,"body":"{}","at":"2026-12-29T12:00:00Z"}`
		}, ""},
		"the architect knows": {func(r map[string]string) {
			r["told.json"] = `[{"attempt":"a1"}]`
		}, "the architect was told"},
		"the architect knows of another attempt": {func(r map[string]string) {
			r["told.json"] = `[{"attempt":"a2"}]`
		}, ""},
		"no launch is current": {func(r map[string]string) {
			r["launches.json"] = strings.ReplaceAll(r["launches.json"], "false", "true")
			r["notices.json"] = `[{"session":"s1","attempt":"a1","launch":2}]`
		}, ""},
		"the daemon starts the agent": {func(r map[string]string) {
			r["starts.json"] = `[{"attempt":"a1"}]`
		}, "the daemon's order to start"},
		"a message that waits for another agent": {func(r map[string]string) {
			r["messages.json"] = `[{"session":"s1","id":"m1","text":"A task waits. Message 1","turn":"t1","proof":"turn"},{"session":"s7","id":"m2","text":"Message 2"}]`
		}, ""},
		"a message that waits": {func(r map[string]string) {
			r["messages.json"] = `[{"session":"s1","id":"m1","text":"A task waits. Message 1","turn":"t1","proof":"turn"},{"session":"s1","id":"m2","text":"Message 2"}]`
		}, "the message m2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			records := good()
			current(records)
			c.alter(records)
			verdict := judged(t, records)
			idle := slices.ContainsFunc(verdict.Findings, func(f judge.Finding) bool { return f.Rule == judge.NoneIdle })
			if idle != (c.held == "") {
				t.Errorf("idle is %t: %+v", idle, verdict)
			}
			if c.held != "" && !slices.ContainsFunc(verdict.Held, func(held string) bool { return strings.Contains(held, c.held) }) {
				t.Errorf("the judge names %q, want %q", verdict.Held, c.held)
			}
		})
	}
}

func TestACurrentTaskThatNoLaunchCarriesIsNamed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		alter func(map[string]string)
		held  string
	}{
		"the agent is idle": {func(map[string]string) {}, ""},
		"a notice for the task before": {func(r map[string]string) {
			r["notices.json"] = `[{"session":"s1","attempt":"a1","launch":2}]`
		}, ""},
		"the architect knows": {func(r map[string]string) {
			r["told.json"] = `[{"attempt":"a2"}]`
		}, "the architect was told"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			records := good()
			records["attempts.json"] = `[{"attempt":"a1"},{"attempt":"a2"}]`
			c.alter(records)
			verdict := judged(t, records)
			named := slices.ContainsFunc(verdict.Findings, func(f judge.Finding) bool {
				return f.Rule == judge.NoneIdle && strings.Contains(f.Text, "the attempt a2") && strings.Contains(f.Text, "no launch with a session")
			})
			if named != (c.held == "") {
				t.Errorf("the attempt without a launch is named: %t; %+v", named, verdict)
			}
			if c.held != "" && !slices.ContainsFunc(verdict.Held, func(held string) bool { return strings.Contains(held, "a2") && strings.Contains(held, c.held) }) {
				t.Errorf("the judge names %q, want %q", verdict.Held, c.held)
			}
		})
	}
}

func TestAnEndOfAnEarlierConversationKeepsItsSession(t *testing.T) {
	t.Parallel()
	records := good()
	records["launches.json"] = strings.Replace(records["launches.json"], `"launch":2,"session":"s1"`, `"launch":2,"session":"s2"`, 1)
	records["journal.json"] = `{"v":1,"run":"g2","conversation":{"id":"s2","cwd":"/work"},"ended":{"s1":1,"s2":1},"ends":[{"turn":"t1","number":1,"conversation":"s1","run":"g1","reason":"interrupted"},{"turn":"t2","number":1,"conversation":"s2","run":"g2","reason":"completed","saved":["k1"]}]}`
	records["ends.json"] = `[{"session":"s1","generation":1,"turn":"t1","number":1,"reason":"interrupted"},{"session":"s2","generation":2,"turn":"t2","number":1,"reason":"completed"}]`
	if found := judged(t, records).Findings; len(found) != 0 {
		t.Errorf("the ends of two conversations gave %+v", found)
	}
	records["ends.json"] = `[{"session":"s2","generation":1,"turn":"t1","number":1,"reason":"interrupted"},{"session":"s2","generation":2,"turn":"t2","number":1,"reason":"completed"}]`
	found := judged(t, records).Findings
	if !slices.ContainsFunc(found, func(f judge.Finding) bool {
		return f.Rule == judge.EndsInOrder && strings.Contains(f.Text, "session s2, and it ran in s1")
	}) {
		t.Errorf("an end under the session that sent it gave %+v", found)
	}
}

func TestAnEndThatNoCopyOfTheJournalHasIsUnknown(t *testing.T) {
	t.Parallel()
	records := good()
	delete(records, "journals/at-the-kill.json")
	found := judged(t, records).Findings
	if len(found) != 1 || found[0].Rule != judge.Unknown || !strings.Contains(found[0].Text, "t1") {
		t.Errorf("an end without a copy of its turn gave %+v, want UNKNOWN for t1", found)
	}
}

func TestARowThatNobodyCanReadIsUnknown(t *testing.T) {
	t.Parallel()
	records := good()
	records["conversations/s1.jsonl"] += "{\"type\":\n"
	found := judged(t, records).Findings
	if len(found) != 1 || found[0].Rule != judge.Unknown {
		t.Errorf("a torn row gave %+v, want UNKNOWN", found)
	}
}

func TestTheEndsOfALostPodAreCountedInItsOwnJournal(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ended string
		want  int
	}{
		"the lost pod's journal has the end":            {`{"s0":1}`, 0},
		"the daemon has one more than the lost journal": {`{"s0":0}`, 1},
		"no journal counts the session":                 {`{}`, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			records := good()
			records["ends.json"] = strings.Replace(records["ends.json"], "[", `[{"session":"s0","generation":1,"turn":"t0","number":1,"reason":"completed"},`, 1)
			records["journals/lost.json"] = `{"v":1,"conversation":{"id":"s0","cwd":"/work"},"ended":` + c.ended + `,"ends":[{"turn":"t0","number":1,"conversation":"s0","run":"g1","reason":"completed"}]}`
			found := judged(t, records).Findings
			if len(found) != c.want || c.want == 1 && found[0].Rule != judge.EndsInOrder {
				t.Errorf("the judge found %+v, want %d findings", found, c.want)
			}
		})
	}
}

func TestAMessageThatThePluginGaveTheProgramIsAPrompt(t *testing.T) {
	t.Parallel()
	for times, want := range []int{1, 0, 1} {
		t.Run(fmt.Sprintf("shown %d times", times), func(t *testing.T) {
			t.Parallel()
			records := good()
			plugin := strings.Replace(person, `"kind":"human"`, `"kind":"plugin","name":"claude-envoy"`, 1)
			records["conversations/s1.jsonl"] = strings.Repeat(plugin+"\n", times) + again + "\n"
			found := judged(t, records).Findings
			if len(found) != want || want == 1 && found[0].Rule != judge.MessageOnce {
				t.Errorf("the judge found %+v, want %d findings", found, want)
			}
		})
	}
}

func TestAnEmptyLineInAConversationIsNoRow(t *testing.T) {
	t.Parallel()
	records := good()
	records["conversations/s1.jsonl"] = "\n" + records["conversations/s1.jsonl"] + "\n"
	if found := judged(t, records).Findings; len(found) != 0 {
		t.Errorf("an empty line gave %+v", found)
	}
}

func TestAMessageThatAModelRequestContainedNeedsNoTurnOfItsOwn(t *testing.T) {
	t.Parallel()
	records := good()
	records["conversations/s1.jsonl"] = given + "\n" + again + "\n"
	records["messages.json"] = `[{"session":"s1","id":"m1","text":"A task waits. Message 1","turn":"t1","proof":"read"}]`
	if found := judged(t, records).Findings; len(found) != 0 {
		t.Errorf("a message with the proof read gave %+v", found)
	}
	records["conversations/s1.jsonl"] += person + "\n"
	if found := judged(t, records).Findings; len(found) != 1 || found[0].Rule != judge.MessageOnce {
		t.Errorf("a message that was read and got a turn too gave %+v", found)
	}
}

func TestARefusalOfAReportThatDispatchHasIsNoFault(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"refused after it arrived": `{"status":409,"body":"{}","at":"2026-12-29T12:00:00Z"}`,
		"taken":                    `{"status":201,"body":"{}","at":"2026-12-29T12:00:00Z"}`,
	} {
		records := good()
		records["saved/k4.json"] = `{"v":1,"key":"k4","kind":"report","attempt":"a1","launch":2}`
		records["saved/k4.answer.json"] = answer
		if found := judged(t, records).Findings; len(found) != 0 {
			t.Errorf("a report that Dispatch has, %s, gave %+v", name, found)
		}
	}
}

func TestALateReportWhoseNextLaunchCountsIsNoFault(t *testing.T) {
	t.Parallel()
	records := good()
	records["saved/k6.json"] = `{"v":1,"key":"k6","kind":"report","attempt":"a1","launch":1}`
	records["saved/k6.answer.json"] = `{"status":200,"body":"{\"status\":\"historical\"}","at":"2026-12-29T12:00:00Z"}`
	if verdict := judged(t, records); len(verdict.Findings) != 0 {
		t.Errorf("the judge found %+v", verdict.Findings)
	}
}

func TestAMessageWithALastingReasonNeedsNoTurn(t *testing.T) {
	t.Parallel()
	records := good()
	records["conversations/s1.jsonl"] = again + "\n"
	records["messages.json"] = `[{"session":"s1","id":"m1","text":"A task waits. Message 1","refused":"stopped"}]`
	if found := judged(t, records).Findings; len(found) != 0 {
		t.Errorf("a message with a lasting reason gave %+v", found)
	}
}

func TestTheJudgeSaysThatItSawNothing(t *testing.T) {
	t.Parallel()
	for name, empty := range map[string]string{
		"attempts.json": "no attempt", "launches.json": "no launch", "ends.json": "no end", "messages.json": "no message", "conversations/s1.jsonl": "no prompt",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			records := good()
			records[name] = "[]"
			if strings.HasSuffix(name, ".jsonl") {
				records[name] = ""
			}
			found := judged(t, records).Findings
			if !slices.ContainsFunc(found, func(f judge.Finding) bool { return f.Rule == judge.Unknown && strings.Contains(f.Text, empty) }) {
				t.Errorf("empty records gave %+v, want UNKNOWN with %q", found, empty)
			}
		})
	}
}

func TestAMissingRecordIsAnErrorAndNoProcessesIsSaid(t *testing.T) {
	t.Parallel()
	records := good()
	delete(records, "processes.json")
	if verdict := judged(t, records); len(verdict.Findings) != 0 || !slices.Equal(verdict.NotJudged, []judge.Rule{judge.SameProcess}) {
		t.Errorf("records without the processes gave %+v, want the rule named as not judged", verdict)
	}
	if verdict, err := judge.Judge(t.TempDir()); err == nil {
		t.Errorf("an empty directory gave the verdict %+v, want an error", verdict)
	}
}
