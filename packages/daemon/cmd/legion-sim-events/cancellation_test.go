package main

//ci:reads packages/daemon/internal/sim/capacity/testdata/policies/* the cancellation matrix reads cr-jobs' captured policy, its capacity input's kept actor logs and diagnostics, and the target runs' job pages
//ci:reads packages/daemon/internal/sim/raw/testdata/captured/github/jobs-actor-*.json the cancellation matrix reads the captured actor runs' job pages

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	capturedPolicies = "../../internal/sim/capacity/testdata/policies"
	capturedGitHub   = "../../internal/sim/raw/testdata/captured/github"
)

// cancellationFixture points the captured writer stream at cr-jobs' captured cancellation policy
// (capacity/testdata/policies/CAPTURED.md): the started act S, the removal N GitHub refused with
// 409, the accepted removals R and X, and the concurrency cancel C, whose newer run's group is not
// proven. The policy is relabelled to this stream's capacity input digest and nothing else. The
// raw directory gains the evidence the policy rests on, as the collector keeps it: each actor
// log's kept lines and each cancelled job's diagnostic from the policy fixture's capacity input,
// and the captured job pages of the target and actor runs. December shapes, not a fit.
func cancellationFixture(t *testing.T) *fixture {
	f := fixtureOf(t, "simulated")
	file, err := os.Open(filepath.Join(capturedPolicies, "capacity-input.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	in := asObject(parseJSON(data, "policy capacity input"), "policy capacity input")
	repo := asObject(asObject(in["repositories"], "repositories")["cybermonklabs/legion"], "repository")
	for _, kind := range []struct{ member, dir string }{{"cancel_logs", "cancel-logs"}, {"cancel_diagnostics", "cancel-diagnostics"}} {
		records := asObject(repo[kind.member], kind.member)
		for _, id := range sortedKeys(records) {
			b, err := json.Marshal(records[id])
			if err != nil {
				t.Fatal(err)
			}
			f.putRaw("capacity/cybermonklabs__legion/"+kind.dir+"/"+id+".json", append(b, '\n'))
		}
	}
	for _, page := range []struct{ dir, file, run string }{
		{capturedPolicies, "jobs-47707008048.json", "47707008048"}, {capturedPolicies, "jobs-47725733999.json", "47725733999"},
		{capturedPolicies, "jobs-47726702534.json", "47726702534"}, {capturedGitHub, "jobs-actor-47708988246.json", "47708988246"},
		{capturedGitHub, "jobs-actor-47708986669.json", "47708986669"}, {capturedGitHub, "jobs-actor-47726720661.json", "47726720661"},
		{capturedGitHub, "jobs-actor-47710288684.json", "47710288684"},
	} {
		b, err := os.ReadFile(filepath.Join(page.dir, page.file))
		if err != nil {
			t.Fatal(err)
		}
		f.putRaw("capacity/cybermonklabs__legion/jobs/"+page.run+".jsonl", b)
	}
	b, err := os.ReadFile(filepath.Join(capturedPolicies, "cancellation-policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := asObject(parseJSON(b, "captured cancellation policy"), "captured cancellation policy")
	p["capacity_input_digest"] = f.header["runner_input_digest"]
	f.header["cancellation_policy_digest"] = f.put("inputs/cancellation-policy.json", p)
	return f
}

// entryOf is the policy entry of members whose field names id.
func entryOf(p object, member, field, id string) object {
	for _, x := range list(p[member], member) {
		if e := asObject(x, member); fmt.Sprint(e[field]) == id {
			return e
		}
	}
	panic("captured policy lacks " + member + " " + id)
}

func (f *fixture) cancellation(mutate func(object)) {
	f.policy("cancellation-policy.json", "cancellation_policy_digest", mutate)
}

func testCancellationEvidence(t *testing.T) {
	t.Run("accepted, refused, unanswered and unjoined records as captured", func(t *testing.T) {
		r := cancellationFixture(t).accepts()
		if !strings.Contains(fmt.Sprint(r["incomplete"]), "47726702534") {
			t.Fatalf("the unjoined concurrency cancel is not left unknown: %v", r["incomplete"])
		}
		t.Log("S joined by its unrefused decision at its step's start; R and X joined by GitHub's acceptance; N's 409 is a call and no stop; C stays unjoined and unknown")
	})
	t.Run("a 409 refusal claimed as an accepted call", func(t *testing.T) {
		f := cancellationFixture(t)
		f.cancellation(func(p object) { entryOf(p, "attempts", "actor_job_id", "146269988295")["outcome"] = "accepted" })
		f.refuses("outcome accepted differs from its retained lines (refused)")
	})
	t.Run("the 409-refused actor claimed as the target's stop", func(t *testing.T) {
		f := cancellationFixture(t)
		f.cancellation(func(p object) {
			entryOf(p, "targets", "run_id", "47707008048")["joins"] = []any{object{"act": "removal_act", "actor_job_id": json.Number("146269988295"), "actor_run_id": json.Number("47708986669"),
				"evidence": "job 146269988295's log line 263 calls the cancel of the run", "request_at": "2026-12-06T22:16:15Z"}}
		})
		f.refuses("claims stop without direct non-refused actor evidence")
	})
	t.Run("an actor whose log was not collected", func(t *testing.T) {
		f := cancellationFixture(t)
		f.putRaw("capacity/cybermonklabs__legion/cancel-logs/146326592723.json", nil)
		f.refuses("cancellation evidence not collected: actor job 146326592723")
	})
	t.Run("competing actors claimed as one join", func(t *testing.T) {
		f := cancellationFixture(t)
		f.cancellation(func(p object) {
			target := entryOf(p, "targets", "run_id", "47707008048")
			target["joins"] = append(list(target["joins"], "joins"), object{"act": "removal_act", "actor_job_id": json.Number("146269988295"), "actor_run_id": json.Number("47708986669"),
				"evidence": "a second actor names the run", "request_at": nil})
		})
		f.refuses("ambiguous cancellation actors cannot prove one successful stop")
	})
	t.Run("an ambiguous target claiming stops", func(t *testing.T) {
		f := cancellationFixture(t)
		f.cancellation(func(p object) {
			target := entryOf(p, "targets", "run_id", "47707008048")
			target["join"], target["reason"] = "ambiguous", "two acts name the run"
			target["joins"] = append(list(target["joins"], "joins"), object{"act": "removal_act", "actor_job_id": json.Number("146269988295"), "actor_run_id": json.Number("47708986669"),
				"evidence": "a second actor names the run", "request_at": nil})
		})
		f.refuses("is ambiguous yet claims stop observations")
	})
	t.Run("a successful stop supported only by step overlap", func(t *testing.T) {
		f := cancellationFixture(t)
		f.cancellation(func(p object) {
			target := entryOf(p, "targets", "run_id", "47726702534")
			target["join"], target["reason"] = "joined", ""
			target["joins"] = []any{object{"act": "removal_act", "actor_job_id": json.Number("146326592723"), "actor_run_id": json.Number("47726720661"),
				"evidence": "the actor job's step ran while the target's jobs stopped", "request_at": "2026-12-07T01:07:05Z"}}
		})
		f.refuses("claims stop without direct non-refused actor evidence; step overlap is insufficient")
	})
	t.Run("a stop observation of an unjoined run", func(t *testing.T) {
		f := cancellationFixture(t)
		f.cancellation(func(p object) {
			act := entryOf(p, "acts", "act", "removal_act")
			act["observations"] = append(list(act["observations"], "observations"), object{"actor_job_id": json.Number("146326592723"), "actor_run_id": json.Number("47726720661"),
				"delay_seconds": 451, "repository": "cybermonklabs/legion", "request_at": "2026-12-07T01:07:05Z", "stopped_at": "2026-12-07T01:14:36Z",
				"target_job_id": json.Number("146327567336"), "target_run_attempt": 1, "target_run_id": json.Number("47726702534")})
		})
		f.refuses("stop observation of run 47726702534 has no unique direct removal_act join by run 47726720661; step overlap is insufficient")
	})
	t.Run("a join request time other than the start of its actor step", func(t *testing.T) {
		f := cancellationFixture(t)
		f.cancellation(func(p object) {
			asObject(list(entryOf(p, "targets", "run_id", "47707008048")["joins"], "joins")[0], "join")["request_at"] = "2026-12-06T22:16:15Z"
		})
		f.refuses("started_act join request time differs from the start of the actor step that wrote its line")
	})
	t.Run("act timing its observations do not give", func(t *testing.T) {
		f := cancellationFixture(t)
		f.cancellation(func(p object) { entryOf(p, "acts", "act", "removal_act")["timing"] = "unknown" })
		f.refuses("act removal_act timing unknown differs from its 46 observations")
	})
	t.Run("a kept log line of no known kind", func(t *testing.T) {
		f := cancellationFixture(t)
		name := "capacity/cybermonklabs__legion/cancel-logs/146326592723.json"
		log := f.doc("raw/" + name)
		asObject(list(log["lines"], "lines")[2], "line")["kind"] = "stopped"
		b, _ := json.Marshal(log)
		f.putRaw(name, append(b, '\n'))
		f.refuses("cancel log line kind stopped unknown")
	})
	t.Run("an inferred call no decision implies", func(t *testing.T) {
		f := cancellationFixture(t)
		name := "capacity/cybermonklabs__legion/cancel-logs/146269995458.json"
		log := f.doc("raw/" + name)
		asObject(list(log["lines"], "lines")[1], "line")["line_number"] = 281
		b, _ := json.Marshal(log)
		f.putRaw(name, append(b, '\n'))
		f.refuses("holds an inferred call no decision implies")
	})
}
