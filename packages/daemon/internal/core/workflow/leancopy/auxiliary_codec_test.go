package leancopy

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func TestAuxiliaryReadCodecKeepsAbsenceAndEmptyInputsDistinct(t *testing.T) {
	t.Parallel()
	type shape struct {
		name string
		read *workflow.AuxiliaryRead
	}
	seen := map[string]string{}
	for _, c := range []shape{
		{"ordinary", nil},
		{"present without an input list", &workflow.AuxiliaryRead{Head: "ht"}},
		{"present with an empty input list", &workflow.AuxiliaryRead{Head: "ht", Inputs: []workflow.Input{}}},
		{"present with an input head", &workflow.AuxiliaryRead{Head: "ht", Inputs: []workflow.Input{{Key: "b", Head: "hb"}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var w leancodec.Writer
			PutRun(&w, workflow.Run{AuxiliaryRead: c.read})
			if previous, exists := seen[string(w.Bytes())]; exists {
				t.Fatalf("run uses the same encoding as %s", previous)
			}
			seen[string(w.Bytes())] = c.name
			PutOwe(&w, workflow.Owe{AuxiliaryRead: c.read})
			r := leancodec.NewReader(w.Bytes())
			run, owe := GetRun(r), GetOwe(r)
			if err := r.Done(); err != nil || !reflect.DeepEqual(run.AuxiliaryRead, c.read) || !reflect.DeepEqual(owe.AuxiliaryRead, c.read) {
				t.Fatalf("run=%+v owe=%+v, want both %+v: %v", run.AuxiliaryRead, owe.AuxiliaryRead, c.read, err)
			}
		})
	}
	t.Run("present empty head is invalid", func(t *testing.T) {
		var w leancodec.Writer
		PutRun(&w, workflow.Run{AuxiliaryRead: &workflow.AuxiliaryRead{}})
		r := leancodec.NewReader(w.Bytes())
		GetRun(r)
		if err := r.Done(); err == nil || !strings.Contains(err.Error(), "nonempty") {
			t.Fatalf("decoder returned %v for a present empty head", err)
		}
	})
}

func TestTaskCodecCarriesNamedAttestationTargets(t *testing.T) {
	t.Parallel()
	for _, ids := range [][]string{nil, {}, {"b", "c"}} {
		original := workflow.Task{ID: "t", EndedUnmerged: true, AttestationTargets: ids}
		var w leancodec.Writer
		PutTask(&w, original)
		r := leancodec.NewReader(w.Bytes())
		got := GetTask(r)
		if err := r.Done(); err != nil || !reflect.DeepEqual(got, original) {
			t.Fatalf("task added after EndedUnmerged: %+v, want %+v: %v", got, original, err)
		}
	}
}

func TestHandoffCodecKeepsAnAuxiliaryReportAcrossReturns(t *testing.T) {
	t.Parallel()
	for _, auxiliary := range []*workflow.AuxiliaryHandoff{nil, {Phase: workflow.Testing},
		{Phase: workflow.Testing, Record: "extra-report"}} {
		want := workflow.Handoff{Role: workflow.Tester, Verdict: workflow.VerdictFail, Auxiliary: auxiliary}
		var w leancodec.Writer
		PutHandoff(&w, want)
		r := leancodec.NewReader(w.Bytes())
		got := GetHandoff(r)
		if err := r.Done(); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("auxiliary report = %+v, want %+v: %v", got.Auxiliary, want.Auxiliary, err)
		}
	}
}
