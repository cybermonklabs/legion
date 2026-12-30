package ciphertoken_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newUseRig(t *testing.T) *rig {
	t.Helper()
	return newRig(t, func(options *ciphertoken.Options) {
		options.ServesReadOnly, options.WaitArm = true, testwait.BoundArm(t)
	})
}

func useOf(answer ciphertoken.Introspection) oauthwire.NumberedUse {
	projects := append([]string{}, answer.Projects...)
	return oauthwire.NumberedUse{
		Kind: oauthwire.UseRecord, Session: answer.Session, Principal: new("account:" + jobService),
		TokenUse:   oauthwire.TokenUse{Person: &answer.Person, Service: &answer.Service, ProjectScope: &answer.ProjectScope, Projects: &projects},
		Principals: []string{}, CoveredBy: []int64{},
	}
}

func narrowedToken(jkt string) ciphertoken.Introspection {
	answer := liveToken(jkt, time.Hour)
	answer.ProjectScope, answer.Scope = oauthwire.ProjectScopeReadNamed, ciphertoken.ScopeRead
	return answer
}

func (r *rig) admits(t *testing.T, caller *signer, token string) ciphertoken.Caller {
	t.Helper()
	got, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token))
	if err != nil {
		t.Fatalf("Verify(%s) refused a live token with a sound proof: %v", token, err)
	}
	return got
}

func (r *rig) admitsOlder(t *testing.T, caller *signer, token string, answer ciphertoken.Introspection) ciphertoken.Caller {
	t.Helper()
	answer.SessionUse = nil
	r.broker.Says(token+"-older", answer)
	older := r.admits(t, caller, token+"-older")
	if older.SessionUse != nil {
		t.Fatalf("an answer without session_use gives the evidence %+v, want none", older.SessionUse)
	}
	return older
}

func TestACallerKeepsTheUseAsTheBrokerWroteIt(t *testing.T) {
	t.Parallel()
	rig := newUseRig(t)
	caller := newSigner(t)
	person := liveToken(caller.jkt, time.Hour)
	person.ProjectScope, person.Projects = ciphertoken.ProjectScopePerson, nil
	spelled := person
	spelled.Person = "Sjawhar@Example.com"
	consented := person
	consented.ProjectScope, consented.Scope = ciphertoken.ProjectScopeConsented, oauthwire.ScopePerson
	consented.SignIn = "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d11"
	for _, row := range []struct {
		name   string
		answer ciphertoken.Introspection
		change func(*oauthwire.NumberedUse)
	}{
		{"one project", liveToken(caller.jkt, time.Hour), func(*oauthwire.NumberedUse) {}},
		{"narrowed project scope", narrowedToken(caller.jkt), func(*oauthwire.NumberedUse) {}},
		{"explicit empty projects", person, func(*oauthwire.NumberedUse) {}},
		{"absent projects", person, func(use *oauthwire.NumberedUse) { use.Projects = nil }},
		{"held for a person", serviceToken(caller.jkt, time.Hour), func(use *oauthwire.NumberedUse) { use.HeldFor = new("Grace@Example.com") }},
		{"explicit empty holder", serviceToken(caller.jkt, time.Hour), func(use *oauthwire.NumberedUse) { use.HeldFor = new("") }},
		{"absent person", serviceToken(caller.jkt, time.Hour), func(use *oauthwire.NumberedUse) { use.Person = nil }},
		{"person in capitals", spelled, func(*oauthwire.NumberedUse) {}},
		{"consented sign-in", consented, func(*oauthwire.NumberedUse) {}},
	} {
		t.Run(row.name, func(t *testing.T) {
			token := strings.ReplaceAll(row.name, " ", "-")
			want := useOf(row.answer)
			row.change(&want)
			row.answer.SessionUse = &want
			rig.broker.Says(token, row.answer)

			got := rig.admits(t, caller, token)
			if !reflect.DeepEqual(got.SessionUse, &want) {
				t.Errorf("the caller's use is %s, want the broker's own %s", asJSON(t, got.SessionUse), asJSON(t, want))
			}
			got.SessionUse = nil
			if older := rig.admitsOlder(t, caller, token, row.answer); !reflect.DeepEqual(got, older) {
				t.Errorf("the evidence changed the caller to %+v, want %+v, the caller of the same answer without it", got, older)
			}
		})
	}
}

func TestAUseThatIsNotTheTokensOwnIsNoEvidenceAndRefusesNothing(t *testing.T) {
	t.Parallel()
	rig := newUseRig(t)
	caller := newSigner(t)
	answer := narrowedToken(caller.jkt)
	changed := func(change func(*oauthwire.NumberedUse)) string {
		use := useOf(answer)
		change(&use)
		return asJSON(t, use)
	}
	for _, row := range []struct{ name, use string }{
		{"another session", changed(func(use *oauthwire.NumberedUse) { use.Session = "ses_another" })},
		{"a seal", changed(func(use *oauthwire.NumberedUse) { use.Kind = oauthwire.SealedRecord })},
		{"an issuance", changed(func(use *oauthwire.NumberedUse) { use.Kind = oauthwire.IssuedWithYes })},
		{"a number", changed(func(use *oauthwire.NumberedUse) { use.Number = 7 })},
		{"a first-token time", changed(func(use *oauthwire.NumberedUse) { use.FirstTokenAt = new(time.Unix(1_800_000_000, 0).UTC()) })},
		{"an attested number", changed(func(use *oauthwire.NumberedUse) { use.UseNumber = new(int64(6)) })},
		{"an own record", changed(func(use *oauthwire.NumberedUse) {
			use.Own = &oauthwire.OwnSessionUse{Number: 3, Kind: oauthwire.OwnUseRecord, Session: use.Session}
		})},
		{"historical principals", changed(func(use *oauthwire.NumberedUse) { use.Principals = []string{"person:mallory"} })},
		{"coverage", changed(func(use *oauthwire.NumberedUse) { use.CoveredBy = []int64{5} })},
		{"no principal", changed(func(use *oauthwire.NumberedUse) { use.Principal = nil })},
		{"another person", changed(func(use *oauthwire.NumberedUse) { use.Person = new("mallory") })},
		{"no person", changed(func(use *oauthwire.NumberedUse) { use.Person = nil })},
		{"a service", changed(func(use *oauthwire.NumberedUse) { use.Service = new("example-fleet") })},
		{"the base project scope", changed(func(use *oauthwire.NumberedUse) { use.ProjectScope = new(ciphertoken.ProjectScopeNamed) })},
		{"another project", changed(func(use *oauthwire.NumberedUse) { use.Projects = &[]string{"OTHER"} })},
		{"no project", changed(func(use *oauthwire.NumberedUse) { use.Projects = &[]string{} })},
		{"absent projects", changed(func(use *oauthwire.NumberedUse) { use.Projects = nil })},
		{"null", `null`},
		{"a string", `"use"`},
		{"a list", `[]`},
		{"a principal of another type", `{"kind":"use","session":"` + answer.Session + `","principal":7}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			token := strings.ReplaceAll(row.name, " ", "-")
			var body map[string]json.RawMessage
			if err := json.Unmarshal([]byte(asJSON(t, answer)), &body); err != nil {
				t.Fatal(err)
			}
			body["session_use"] = json.RawMessage(row.use)
			rig.broker.SaysRaw(token, asJSON(t, body))

			got := rig.admits(t, caller, token)
			if older := rig.admitsOlder(t, caller, token, answer); !reflect.DeepEqual(got, older) {
				t.Errorf("the use %s gives the caller %+v, want %+v, the caller of the same answer without it", row.use, got, older)
			}
		})
	}
}

func TestOneCallersUseIsNotTheNextCallers(t *testing.T) {
	t.Parallel()
	rig := newUseRig(t)
	caller := newSigner(t)
	const token = "a-token-presented-twice"
	answer := liveToken(caller.jkt, time.Hour)
	want := useOf(answer)
	want.HeldFor = new("grace@example.com")
	answer.SessionUse = &want
	rig.broker.Says(token, answer)

	first := rig.admits(t, caller, token).SessionUse
	if first == nil {
		t.Fatal("the first caller carries no evidence")
	}
	for _, text := range []*string{first.Principal, first.Person, first.Service, first.HeldFor, first.ProjectScope} {
		*text = "changed"
	}
	(*first.Projects)[0] = "CHANGED"
	first.Session = "changed"

	second := rig.admits(t, caller, token).SessionUse
	if asked := rig.broker.Count(); asked != 1 {
		t.Fatalf("two presentations cost %d introspections, want 1: the second caller must come from the kept answer", asked)
	}
	if !reflect.DeepEqual(second, &want) {
		t.Errorf("after the first caller changed its use, the second carries %s, want %s", asJSON(t, second), asJSON(t, want))
	}
}

func TestAnAnswerThatIsNotLiveGivesNoCallerWhateverUseItCarries(t *testing.T) {
	t.Parallel()
	rig := newUseRig(t)
	caller := newSigner(t)
	const token = "an-ended-token"
	answer := liveToken(caller.jkt, time.Hour)
	answer.SessionUse = new(useOf(answer))
	answer.Active = false
	rig.broker.Says(token, answer)
	got, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
	if !errors.Is(err, ciphertoken.ErrNotActive) || !reflect.DeepEqual(got, ciphertoken.Caller{}) {
		t.Fatalf("Verify = %+v, %v; want no caller and ErrNotActive", got, err)
	}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
