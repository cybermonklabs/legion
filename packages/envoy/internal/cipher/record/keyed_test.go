package record

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
)

type scopedStored struct {
	canonical string
	at        time.Time
}

type scopedFixture struct {
	at          time.Time
	parent      KeyRequest
	parentID    string
	aggregate   Aggregate
	aggregateID string
	stored      map[string]scopedStored
	events      map[string][]TerminalEvent
	revoked     map[string]bool
	state       KeyState
	verifier    *ChainVerifier
}

func (f *scopedFixture) put(t *testing.T, body KeyedBody, at time.Time) string {
	t.Helper()
	canonical, err := body.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	id, err := body.ID()
	if err != nil {
		t.Fatal(err)
	}
	f.stored[id] = scopedStored{canonical, at}
	return id
}

func scopedRecordFixture(t *testing.T, target bool) *scopedFixture {
	t.Helper()
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f := &scopedFixture{at: at, stored: map[string]scopedStored{}, events: map[string][]TerminalEvent{}, revoked: map[string]bool{}}
	names := []string{"AUTO_TOKEN", "JUDGE_KEY", "OWNER_KEY"}
	var locations []string
	if target {
		names, locations = []string{"JUDGE_KEY"}, []string{"https://github.com/example/repository"}
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := Sign(key, "https://secrets.test", SecretDetails(names, locations), "read the requested project", "", new(600), at)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := VerifyRequestObject(signed, "https://secrets.test", time.Minute, at)
	if err != nil {
		t.Fatal(err)
	}
	f.parent = KeyRequest{Request: signed, Approver: AggregateApprover, Enrollment: podBody(signed).Enrollment, LifetimeSeconds: 600, RulesVersion: "creation-policy", ExpiresAt: at.Add(12 * time.Hour)}
	for _, name := range names {
		binding := KeyBinding{Name: name, Decision: "approval", Approver: "owner@example.com", Authority: FrozenAuthority{Source: "memory:" + name, ProfileDigest: strings.Repeat("a", 64), Kind: &KindReach{Hosts: []string{"api.example.com"}, Headers: []string{"Authorization"}}}}
		if name == "JUDGE_KEY" {
			binding.Approver = "judge-owner@example.com"
		}
		if target {
			binding.Authority.Target = obj.Details[0].Target()
		}
		if name == "AUTO_TOKEN" {
			binding.Decision, binding.Approver = "automatic", ""
		}
		f.parent.Keys = append(f.parent.Keys, binding)
	}
	f.parentID = f.put(t, KeyedBody{Mode: "request", Request: &f.parent}, at)
	f.aggregate = Aggregate{Request: signed, Parent: f.parentID, Approver: AggregateApprover, LifetimeSeconds: 600}
	for _, binding := range f.parent.Keys {
		row := KeyRow{Name: binding.Name, Decision: binding.Decision, Authority: binding.Authority}
		if binding.Decision == "automatic" {
			f.aggregate.Automatic = append(f.aggregate.Automatic, AutomaticKey{Name: binding.Name, Authority: binding.Authority})
		} else {
			child := ScopedKey{Request: signed, Parent: f.parentID, Name: binding.Name, Approver: binding.Approver, LifetimeSeconds: 600, Authority: binding.Authority}
			id := f.put(t, KeyedBody{Mode: "scoped-key", Scoped: &child}, at.Add(6*time.Hour))
			event := TerminalEvent{Event: "approved", Login: binding.Approver, Actor: HumanActor(binding.Approver)}
			if binding.Name == "JUDGE_KEY" {
				event = TerminalEvent{Event: "approved", Actor: JudgeActor(judgeModel)}
			}
			f.events[id] = []TerminalEvent{event}
			f.aggregate.Keys = append(f.aggregate.Keys, ScopedReference{Name: binding.Name, RecordID: id})
			row.Approver, row.LifetimeSeconds, row.Result, row.Actor, row.RecordID = child.Approver, new(600), "granted", event.Actor, id
		}
		f.state.Rows = append(f.state.Rows, row)
	}
	f.finish(t)
	f.verifier = &ChainVerifier{Kind: KindAgentSecret, Audience: "https://secrets.test", Skew: time.Minute,
		FetchRecord: func(_ context.Context, id string) (string, time.Time, bool, error) {
			s, ok := f.stored[id]
			return s.canonical, s.at, ok, nil
		},
		FetchDecisions: func(_ context.Context, id string) ([]TerminalEvent, error) { return f.events[id], nil },
		Revoked:        func(_ context.Context, id string) (bool, error) { return f.revoked[id], nil },
		FetchKeyState: func(_ context.Context, parent string) (KeyState, error) {
			if parent != f.parentID {
				return KeyState{}, errors.New("foreign parent lookup")
			}
			return f.state, nil
		},
		JudgeSeconds: func(name string) (uint32, bool) { return 900, name == "JUDGE_KEY" },
	}
	return f
}

func (f *scopedFixture) finish(t *testing.T) {
	t.Helper()
	f.aggregateID = f.put(t, KeyedBody{Mode: "aggregate", Aggregate: &f.aggregate}, f.at.Add(6*time.Hour+time.Minute))
	f.events[f.aggregateID] = []TerminalEvent{{Event: "approved", Actor: AggregateActor}}
	f.state.Mode, f.state.AggregateRecordID = "per-key", f.aggregateID
}

func (f *scopedFixture) changeKey(t *testing.T, name string, change func(*ScopedKey)) {
	t.Helper()
	for i, ref := range f.aggregate.Keys {
		if ref.Name != name {
			continue
		}
		body, err := ParseKeyedBody(f.stored[ref.RecordID].canonical)
		if err != nil {
			t.Fatal(err)
		}
		change(body.Scoped)
		id := f.put(t, body, f.stored[ref.RecordID].at)
		f.events[id] = f.events[ref.RecordID]
		f.aggregate.Keys[i].RecordID = id
		for j := range f.state.Rows {
			if f.state.Rows[j].Name == name {
				f.state.Rows[j].RecordID = id
			}
		}
		f.finish(t)
		return
	}
	t.Fatal("no such key")
}

func (f *scopedFixture) reparent(t *testing.T) {
	t.Helper()
	f.parentID = f.put(t, KeyedBody{Mode: "request", Request: &f.parent}, f.at)
	f.aggregate.Parent = f.parentID
	for _, binding := range f.parent.Keys {
		if binding.Decision == "automatic" {
			continue
		}
		f.changeKey(t, binding.Name, func(k *ScopedKey) { k.Parent = f.parentID; k.Approver = binding.Approver })
		for i := range f.state.Rows {
			if f.state.Rows[i].Name == binding.Name {
				f.state.Rows[i].Approver = binding.Approver
			}
		}
	}
	f.finish(t)
}

func TestScopedRecordsPreserveLegacyAuthority(t *testing.T) {
	t.Run("v1-byte-exact", func(t *testing.T) {
		body := podBody("eyJ.fake.jws")
		want := "agent-secrets-record/v1\nrequest: eyJ.fake.jws\napprover: sjawhar\nenrollment: pod\t0b6c2f6e-pod-uid\t-\nlifetime_seconds: 3600\nrules_version: ab12\nexpires_at: 2026-09-27T12:00:00Z\ncode: -\n"
		if body.Canonical() != want {
			t.Fatal("legacy bytes changed")
		}
		parsed, err := VerifyBodyReproducesID(want, body.ID())
		if err != nil || parsed.Canonical() != want {
			t.Fatalf("legacy record: %v", err)
		}
	})
	t.Run("mixed-actors-and-late-created-records", func(t *testing.T) {
		f := scopedRecordFixture(t, false)
		got, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID)
		if err != nil || len(got.Keys) != 2 || got.Keys[0].Event.Actor != JudgeActor(judgeModel) || got.Keys[1].Event.Login != "owner@example.com" {
			t.Fatalf("late aggregate: %+v, %v", got, err)
		}
		for _, stored := range f.stored {
			if _, err := ParseBody(stored.canonical); err == nil {
				t.Fatal("v1 parser accepted v2")
			}
			if body, err := ParseKeyedBody(stored.canonical); err != nil {
				t.Fatal(err)
			} else if back, err := body.Canonical(); err != nil || back != stored.canonical {
				t.Fatalf("v2 round-trip: %v", err)
			}
		}
		if MayDecide(KindAgentSecret, AggregateApprover, "", AggregateApprover, nil) || MayDecide(KindLauncherCredential, AggregateApprover, "service", "person@example.com", nil) {
			t.Fatal("aggregate placeholder became a person")
		}
		if !MayDecide(KindAgentSecret, "aggregate", "", "aggregate", nil) {
			t.Fatal("a legacy GitHub login lost authority")
		}
	})
	for name, change := range map[string]func(*testing.T, *scopedFixture){
		"wrong-parent-provenance": func(t *testing.T, f *scopedFixture) {
			other := f.parent
			other.RulesVersion = "other-parent"
			otherID := f.put(t, KeyedBody{Mode: "request", Request: &other}, f.at)
			f.changeKey(t, "JUDGE_KEY", func(k *ScopedKey) { k.Parent = otherID })
		},
		"wrong-name": func(t *testing.T, f *scopedFixture) {
			f.changeKey(t, "JUDGE_KEY", func(k *ScopedKey) { k.Name = "FOREIGN_KEY" })
		},
		"wrong-original-request": func(t *testing.T, f *scopedFixture) {
			other := scopedRecordFixture(t, false)
			f.changeKey(t, "JUDGE_KEY", func(k *ScopedKey) { k.Request = other.parent.Request })
		},
		"wrong-lifetime": func(t *testing.T, f *scopedFixture) {
			f.changeKey(t, "JUDGE_KEY", func(k *ScopedKey) { k.LifetimeSeconds = 601 })
		},
		"wrong-source": func(t *testing.T, f *scopedFixture) {
			f.changeKey(t, "JUDGE_KEY", func(k *ScopedKey) { k.Authority.Source = "memory:OTHER" })
		},
		"wrong-type": func(t *testing.T, f *scopedFixture) {
			f.changeKey(t, "JUDGE_KEY", func(k *ScopedKey) { k.Authority.Source = "mint:github-app:memory:JUDGE_KEY" })
		},
		"changed-prior-digest": func(t *testing.T, f *scopedFixture) {
			f.changeKey(t, "JUDGE_KEY", func(k *ScopedKey) { k.Authority.ProfileDigest = strings.Repeat("b", 64) })
		},
		"wrong-kind": func(t *testing.T, f *scopedFixture) {
			f.changeKey(t, "JUDGE_KEY", func(k *ScopedKey) {
				k.Authority.Kind = &KindReach{Hosts: []string{"other.example.com"}, Headers: []string{"Authorization"}}
			})
		},
		"wrong-approver": func(t *testing.T, f *scopedFixture) {
			f.changeKey(t, "JUDGE_KEY", func(k *ScopedKey) { k.Approver = "other@example.com" })
		},
		"wrong-human-actor": func(t *testing.T, f *scopedFixture) {
			for _, ref := range f.aggregate.Keys {
				if ref.Name == "OWNER_KEY" {
					f.events[ref.RecordID] = []TerminalEvent{{Event: "approved", Login: "other@example.com", Actor: HumanActor("other@example.com")}}
				}
			}
			for i := range f.state.Rows {
				if f.state.Rows[i].Name == "OWNER_KEY" {
					f.state.Rows[i].Actor = HumanActor("other@example.com")
				}
			}
		},
		"human-actor-login-mismatch": func(t *testing.T, f *scopedFixture) {
			for _, ref := range f.aggregate.Keys {
				if ref.Name == "OWNER_KEY" {
					f.events[ref.RecordID][0].Login = "other@example.com"
				}
			}
		},
		"judge-login-is-not-person": func(t *testing.T, f *scopedFixture) {
			for _, ref := range f.aggregate.Keys {
				if ref.Name == "JUDGE_KEY" {
					f.events[ref.RecordID][0].Login = "owner@example.com"
				}
			}
		},
		"judge-bound-lowered": func(t *testing.T, f *scopedFixture) {
			f.verifier.JudgeSeconds = func(string) (uint32, bool) { return 599, true }
		},
		"judge-tier-removed": func(t *testing.T, f *scopedFixture) {
			f.verifier.JudgeSeconds = func(string) (uint32, bool) { return 0, false }
		},
		"missing-scoped-record": func(t *testing.T, f *scopedFixture) { delete(f.stored, f.aggregate.Keys[0].RecordID) },
		"missing-coverage":      func(t *testing.T, f *scopedFixture) { f.aggregate.Keys = f.aggregate.Keys[:1]; f.finish(t) },
		"missing-automatic":     func(t *testing.T, f *scopedFixture) { f.aggregate.Automatic = nil; f.finish(t) },
		"duplicate-terminal": func(t *testing.T, f *scopedFixture) {
			id := f.aggregate.Keys[0].RecordID
			f.events[id] = append(f.events[id], f.events[id][0])
		},
		"denied-constituent":                 func(t *testing.T, f *scopedFixture) { f.events[f.aggregate.Keys[0].RecordID][0].Event = "denied" },
		"revoked-constituent":                func(t *testing.T, f *scopedFixture) { f.revoked[f.aggregate.Keys[0].RecordID] = true },
		"row-revoked-constituent":            func(t *testing.T, f *scopedFixture) { f.state.Rows[1].Revoked = true },
		"legacy-projection-is-not-authority": func(t *testing.T, f *scopedFixture) { f.state.Mode = "legacy" },
		"missing-key-row":                    func(t *testing.T, f *scopedFixture) { f.state.Rows = f.state.Rows[1:] },
		"duplicate-key-row":                  func(t *testing.T, f *scopedFixture) { f.state.Rows[1] = f.state.Rows[0] },
		"automatic-authority-tamper": func(t *testing.T, f *scopedFixture) {
			f.aggregate.Automatic[0].Authority.Source = "memory:OTHER"
			f.finish(t)
		},
		"aggregate-is-not-one-owner": func(t *testing.T, f *scopedFixture) {
			f.events[f.aggregateID] = []TerminalEvent{{Event: "approved", Login: "owner@example.com", Actor: HumanActor("owner@example.com")}}
		},
		"scoped-alone-releases-nothing":  func(t *testing.T, f *scopedFixture) { f.aggregateID = f.aggregate.Keys[0].RecordID },
		"request-alone-releases-nothing": func(t *testing.T, f *scopedFixture) { f.aggregateID = f.parentID },
		"cyclic-parent":                  func(t *testing.T, f *scopedFixture) { f.aggregate.Parent = f.aggregate.Keys[0].RecordID; f.finish(t) },
		"parent-final-refusal": func(t *testing.T, f *scopedFixture) {
			f.events[f.parentID] = []TerminalEvent{{Event: "denied", Actor: JudgeActor(judgeModel)}}
		},
		"child-after-deadline": func(t *testing.T, f *scopedFixture) {
			id := f.aggregate.Keys[0].RecordID
			s := f.stored[id]
			s.at = f.parent.ExpiresAt
			f.stored[id] = s
		},
		"aggregate-after-deadline": func(t *testing.T, f *scopedFixture) {
			s := f.stored[f.aggregateID]
			s.at = f.parent.ExpiresAt
			f.stored[f.aggregateID] = s
		},
		"child-content-edited": func(t *testing.T, f *scopedFixture) {
			id := f.aggregate.Keys[0].RecordID
			s := f.stored[id]
			s.canonical = strings.Replace(s.canonical, "memory:JUDGE_KEY", "memory:OTHER_KEY", 1)
			f.stored[id] = s
		},
		"missing-revocation-reader": func(t *testing.T, f *scopedFixture) { f.verifier.Revoked = nil },
		"missing-key-state-reader":  func(t *testing.T, f *scopedFixture) { f.verifier.FetchKeyState = nil },
		"wrong-parent-audience":     func(t *testing.T, f *scopedFixture) { f.verifier.Audience = "https://another-broker.test" },
		// Each of the next three rows leaves one fault alone: every other record, row and
		// reference agrees with the re-stored parent, so only the signed request's own coverage
		// or lifetime refuses the chain.
		"missing-signed-name": func(t *testing.T, f *scopedFixture) {
			// OWNER_KEY is signed, and left out of the parent, its row and the aggregate.
			f.parent.Keys = slices.DeleteFunc(f.parent.Keys, func(k KeyBinding) bool { return k.Name == "OWNER_KEY" })
			f.aggregate.Keys = slices.DeleteFunc(f.aggregate.Keys, func(k ScopedReference) bool { return k.Name == "OWNER_KEY" })
			f.state.Rows = slices.DeleteFunc(f.state.Rows, func(r KeyRow) bool { return r.Name == "OWNER_KEY" })
			f.reparent(t)
		},
		"foreign-signed-name": func(t *testing.T, f *scopedFixture) {
			// OWNER_KEY's scoped record, reference, row and binding are all renamed to a name
			// the request never signed.
			const foreign = "ZZZ_FOREIGN_KEY"
			f.changeKey(t, "OWNER_KEY", func(k *ScopedKey) { k.Name = foreign })
			for i := range f.aggregate.Keys {
				if f.aggregate.Keys[i].Name == "OWNER_KEY" {
					f.aggregate.Keys[i].Name = foreign
				}
			}
			for i := range f.state.Rows {
				if f.state.Rows[i].Name == "OWNER_KEY" {
					f.state.Rows[i].Name = foreign
				}
			}
			f.parent.Keys[2].Name = foreign
			f.reparent(t)
		},
		"accepted-lifetime-is-not-resigned": func(t *testing.T, f *scopedFixture) {
			// The parent, the aggregate, every scoped key and every approval row accept 601
			// seconds, where the request signed 600.
			f.parent.LifetimeSeconds, f.aggregate.LifetimeSeconds = 601, 601
			for _, binding := range f.parent.Keys {
				if binding.Decision != "automatic" {
					f.changeKey(t, binding.Name, func(k *ScopedKey) { k.LifetimeSeconds = 601 })
				}
			}
			for i := range f.state.Rows {
				if f.state.Rows[i].LifetimeSeconds != nil {
					f.state.Rows[i].LifetimeSeconds = new(601)
				}
			}
			f.reparent(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := scopedRecordFixture(t, false)
			if _, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID); err != nil {
				t.Fatalf("invalid positive control: %v", err)
			}
			change(t, f)
			if _, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID); !errors.Is(err, ErrChainBroken) {
				t.Fatalf("VerifyAggregate = %v, want ErrChainBroken", err)
			}
		})
	}
	t.Run("signed-target", func(t *testing.T) {
		f := scopedRecordFixture(t, true)
		if _, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID); err != nil {
			t.Fatal(err)
		}
		f.changeKey(t, "JUDGE_KEY", func(k *ScopedKey) { k.Authority.Target = Target{Account: "example", Repositories: []string{"another"}} })
		if _, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID); !errors.Is(err, ErrChainBroken) {
			t.Fatalf("target tamper = %v", err)
		}
	})
	t.Run("shared-scoped-approver", func(t *testing.T) {
		f := scopedRecordFixture(t, false)
		f.parent.Keys[2].Approver = AnyoneApprover
		f.reparent(t)
		if _, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("group-scoped-actors", func(t *testing.T) {
		f := scopedRecordFixture(t, false)
		f.parent.Keys[1].Approver = testGroupForm
		f.parent.Keys[2].Approver = testGroupForm
		f.reparent(t)
		for _, ref := range f.aggregate.Keys {
			if ref.Name == "OWNER_KEY" {
				f.events[ref.RecordID] = []TerminalEvent{{Event: "approved", Login: testMember, Actor: HumanActor(testMember)}}
			}
		}
		for i := range f.state.Rows {
			if f.state.Rows[i].Name == "OWNER_KEY" {
				f.state.Rows[i].Actor = HumanActor(testMember)
			}
		}
		directory := memberDirectory()
		f.verifier.Groups = directory
		if _, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID); err != nil {
			t.Fatal(err)
		}
		directory.MarkStale(testGroup)
		if _, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID); !errors.Is(err, ErrApproverNotAdmittedNow) {
			t.Fatalf("stale human group = %v", err)
		}
		// Judge ownership of a group is not a member's approval.
		f = scopedRecordFixture(t, true)
		f.parent.Keys[0].Approver = testGroupForm
		f.reparent(t)
		f.verifier.Groups = directory
		if _, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID); err != nil {
			t.Fatalf("group-owned judge = %v", err)
		}
	})
	t.Run("row-source-move-keeps-content-addressed-source", func(t *testing.T) {
		f := scopedRecordFixture(t, false)
		for i := range f.state.Rows {
			f.state.Rows[i].Authority.Source = "memory:new-prefix-" + f.state.Rows[i].Name
		}
		got, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Keys[0].Scoped.Authority.Source != "memory:JUDGE_KEY" || got.Record.Automatic[0].Authority.Source != "memory:AUTO_TOKEN" {
			t.Fatal("a row rewrite replaced content-addressed source authority")
		}
	})
	t.Run("broken-key-wins-over-stale-group", func(t *testing.T) {
		f := scopedRecordFixture(t, false)
		f.parent.Keys[1].Approver = testGroupForm
		f.reparent(t)
		for _, ref := range f.aggregate.Keys {
			event := TerminalEvent{Event: "approved", Actor: JudgeActor(judgeModel)}
			if ref.Name == "JUDGE_KEY" {
				event = TerminalEvent{Event: "approved", Login: testMember, Actor: HumanActor(testMember)}
			}
			f.events[ref.RecordID] = []TerminalEvent{event}
			for i := range f.state.Rows {
				if f.state.Rows[i].Name == ref.Name {
					f.state.Rows[i].Actor = event.Actor
				}
			}
		}
		f.verifier.JudgeSeconds = func(name string) (uint32, bool) { return 900, name == "OWNER_KEY" }
		directory := memberDirectory()
		f.verifier.Groups = directory
		if _, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID); err != nil {
			t.Fatal(err)
		}
		directory.MarkStale(testGroup)
		f.verifier.JudgeSeconds = func(name string) (uint32, bool) { return 599, name == "OWNER_KEY" }
		if _, err := f.verifier.VerifyAggregate(context.Background(), f.aggregateID); !errors.Is(err, ErrChainBroken) || errors.Is(err, ErrApproverNotAdmittedNow) {
			t.Fatalf("a stale group hid a broken later key: %v", err)
		}
	})
	t.Run("tagged-shape-and-canonical-refusals", func(t *testing.T) {
		f := scopedRecordFixture(t, false)
		for _, body := range []KeyedBody{
			{Mode: "request", Request: &f.parent, Aggregate: &f.aggregate},
			{Mode: "request"},
			{Mode: "unknown", Request: &f.parent},
		} {
			if _, err := body.Canonical(); err == nil {
				t.Fatal("invalid tagged shape admitted")
			}
		}
		a := f.aggregate
		a.Keys = append([]ScopedReference(nil), a.Keys...)
		a.Keys[1] = a.Keys[0]
		if _, err := (KeyedBody{Mode: "aggregate", Aggregate: &a}).Canonical(); err == nil {
			t.Fatal("duplicate reference admitted")
		}
		a.Keys[1] = f.aggregate.Keys[1]
		a.Keys[1].RecordID = a.Keys[0].RecordID
		if _, err := (KeyedBody{Mode: "aggregate", Aggregate: &a}).Canonical(); err == nil {
			t.Fatal("one scoped record covered two different names")
		}
		raw := f.stored[f.aggregateID].canonical
		for _, mutated := range []string{strings.Replace(raw, `"mode":"aggregate"`, `"mode":"aggregate","extra":true`, 1), strings.Replace(raw, `"mode":"aggregate"`, `"mode":"aggregate","mode":"aggregate"`, 1), raw + "\n", strings.Replace(raw, `"mode":`, `"mode" :`, 1)} {
			if _, err := ParseKeyedBody(mutated); err == nil {
				t.Fatal("noncanonical or foreign field admitted")
			}
		}
	})
}
