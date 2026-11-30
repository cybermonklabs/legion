package requests

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// retagOnAsk is a projectaccess.Access that runs retag the first time it is asked about project,
// before it passes the question on: a policy refresh that lands while a reader of a row is between
// its person rule's read of the policy and the answer it builds.
type retagOnAsk struct {
	inner   projectaccess.Access
	project string
	retag   func()
	once    sync.Once
	fired   atomic.Bool
}

func (r *retagOnAsk) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	if project == r.project {
		r.once.Do(func() {
			r.retag()
			r.fired.Store(true)
		})
	}
	return r.inner.Access(ctx, project, person)
}

func (r *retagOnAsk) MemberKind(ctx context.Context, person string) (string, error) {
	return r.inner.MemberKind(ctx, person)
}

func (r *retagOnAsk) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return r.inner.States(ctx, projects)
}

func TestARecordIsReadOnThePolicyItsPersonRuleChecked(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	pod, podKey := everyonesPod(t, m, "pod-policy-read", "")
	pending, err := m.Create(t.Context(), pod, signRequest(t, m, podKey, "work for "+teamProject+"-1", "SHARED_KEY"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create(SHARED_KEY) = %+v, %v; want it pending", pending, err)
	}
	front := &retagOnAsk{inner: m.Projects, project: teamProject, retag: func() {
		retag(t, m, taggedSecret("SHARED_KEY", policy.OwnerShared, policy.TierHuman, privProject, "shared-v1"))
	}}
	m.Projects = front

	detail, err := m.ReadRecordFor(t.Context(), *pending.RecordID, outsider)
	if !front.fired.Load() {
		t.Fatal("the person rule asked Dispatch nothing about TEAM, so the policy never changed under it: the test is blind")
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		t.Fatalf("ReadRecordFor(%s) as SHARED_KEY turns PRIV's = %v; want the record its rule checked, or pgx.ErrNoRows", outsider, err)
	case slices.ContainsFunc(detail.SecretProjects, func(p SecretProject) bool { return p.Project == privProject }):
		t.Fatalf("ReadRecordFor(%s) as SHARED_KEY turns PRIV's = projects %v; want none of PRIV's, which nobody asked whether %s may see", outsider, detail.SecretProjects, outsider)
	}

	if _, err := m.ReadRecordFor(t.Context(), *pending.RecordID, outsider); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("ReadRecordFor(%s) once SHARED_KEY is PRIV's = %v; want pgx.ErrNoRows", outsider, err)
	}
	shown, err := m.ReadRecordFor(t.Context(), *pending.RecordID, insider)
	if want := []SecretProject{{Name: "SHARED_KEY", Project: privProject, Private: true}}; err != nil || !slices.Equal(shown.SecretProjects, want) {
		t.Errorf("ReadRecordFor(%s) once SHARED_KEY is PRIV's = projects %v, %v; want %v", insider, shown.SecretProjects, err, want)
	}
}

func TestAPersonsRecordIsJudgedOnTheFactsHideUnseenReads(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	nameProjects(t, m, enr, teamProject)
	pending, err := m.Create(t.Context(), enr, signRequest(t, m, key, teamProject+"-1: rotate the deploy key", "DEEL_API_KEY"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want it pending", pending, err)
	}
	want, err := m.readRowFacts(t.Context(), recordKey, *pending.RecordID)
	if err != nil {
		t.Fatalf("readRowFacts(the record): %v", err)
	}
	if want.approver == nil || want.holder.ID != enr || len(want.names) == 0 || len(want.sessionProjects) == 0 || want.reason == "" {
		t.Fatalf("readRowFacts(the record) = %+v; want its approver, holder, names, projects and reason set, or the comparison below sees nothing", want)
	}
	var got rowFacts
	if _, err := m.readRecord(t.Context(), *pending.RecordID, func(f rowFacts) ([]SecretProject, error) {
		got = f
		return nil, nil
	}); err != nil {
		t.Fatalf("readRecord(the record): %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("readRecord handed its person rule %+v; want what HideUnseen reads, %+v", got, want)
	}
}
