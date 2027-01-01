package google_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
)

func exchangeClaims() exchange.Claims { return exchange.Claims{} }

func TestReadIdentityReadsGooglesClaimShapes(t *testing.T) {
	whole := google.ReadIdentity(googleToken(pinnedAccount, true, cloudProject, instanceName))
	if whole.Account != pinnedAccount || !whole.EmailVerified || !whole.Compute.Whole() || whole.Compute.Empty() {
		t.Fatalf("ReadIdentity(a VM's token) = %+v, want the account, a verified email and the whole instance", whole)
	}
	if whole.Compute.Project != cloudProject || whole.Compute.Instance != instanceName ||
		whole.Compute.Zone != "example-zone-a" || whole.Compute.InstanceID != "1234567890" {
		t.Errorf("ReadIdentity read the instance as %+v", whole.Compute)
	}
	none := google.ReadIdentity(googleToken(poolAccount, "true", "", ""))
	if none.Account != poolAccount || !none.EmailVerified || !none.Compute.Empty() || none.Compute.Whole() {
		t.Fatalf("ReadIdentity(a pool's token) = %+v, want the account, a verified email and no instance", none)
	}
	odd := google.ReadIdentity(map[string]any{"email": 7, "email_verified": "yes", "google": "not an object"})
	if odd != (google.Identity{}) {
		t.Errorf("ReadIdentity(claims of other shapes) = %+v, want every field empty", odd)
	}
}

func machineRead(account string) identity.Subject {
	return identity.Subject{Kind: identity.SubjectMachine, Account: identity.Account{Kind: google.Kind, Address: account}, Principal: "google:" + account}
}

func TestMachineSubjectNamesOneMachineAndTheKeyItHolds(t *testing.T) {
	p := listed(t)
	onInstance := google.ReadIdentity(googleToken(pinnedAccount, true, cloudProject, instanceName))
	onNone := google.ReadIdentity(googleToken(poolAccount, true, "", ""))

	instanceSubject := google.MachineSubject(onInstance, "thumbprint-one")
	if want := pinnedAccount + "@" + cloudProject + "/example-zone-a/1234567890#thumbprint-one"; instanceSubject != want {
		t.Fatalf("MachineSubject(a Compute Engine machine) = %q, want %q", instanceSubject, want)
	}
	if other := google.MachineSubject(onInstance, "thumbprint-two"); other == instanceSubject {
		t.Errorf("another key on the same instance asks for the subject %q the machine's own credential holds; a copied token must move no credential", instanceSubject)
	}
	first := google.MachineSubject(onNone, "thumbprint-one")
	if want := poolAccount + "#thumbprint-one"; first != want {
		t.Fatalf("MachineSubject(a machine minted on no instance) = %q, want %q", first, want)
	}
	if second := google.MachineSubject(onNone, "thumbprint-two"); second == first {
		t.Errorf("two machines of %s with keys of their own share the subject %q; each must hold a credential of its own", poolAccount, first)
	}
	for _, c := range []struct {
		subject string
		want    identity.Subject
		claimed bool
	}{
		{subject: instanceSubject, want: machineRead(pinnedAccount), claimed: true},
		{subject: first, want: machineRead(poolAccount), claimed: true},
		{subject: "system:serviceaccount:legion-system:legion-daemon"},
		{subject: pinnedAccount},
		{subject: "#thumbprint-one"},
		{subject: ""},
	} {
		if got, claimed := p.ReadSubject(c.subject); got != c.want || claimed != c.claimed {
			t.Errorf("ReadSubject(%q) = %+v, %t; want %+v, %t", c.subject, got, claimed, c.want, c.claimed)
		}
	}
}

func TestPersonSubjectNamesOneSignInAndReadsItsMachineBack(t *testing.T) {
	p := listed(t)
	const (
		boxOne = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		boxTwo = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	)
	subjects := map[string]struct {
		subject, account string
	}{
		"one person on one box":                  {google.PersonSubject(person, pinnedAccount, boxOne), pinnedAccount},
		"the same person on another box":         {google.PersonSubject(person, pinnedAccount, boxTwo), pinnedAccount},
		"the same person on another fleet's box": {google.PersonSubject(person, poolAccount, boxOne), poolAccount},
		"another person on the first box":        {google.PersonSubject(stranger, pinnedAccount, boxOne), pinnedAccount},
	}
	seen := map[string]string{}
	for name, c := range subjects {
		if other, taken := seen[c.subject]; taken {
			t.Errorf("%s and %s spell one subject, %q: each sign-in holds a credential of its own", name, other, c.subject)
		}
		seen[c.subject] = name
		want := identity.Subject{Kind: identity.SubjectSignIn, Account: identity.Account{Kind: google.Kind, Address: c.account}, Principal: "google:" + c.account}
		if got, claimed := p.ReadSubject(c.subject); got != want || !claimed {
			t.Errorf("ReadSubject(%q) = %+v, %t; want %+v: it is what holds the sign-in to a listed fleet", c.subject, got, claimed, want)
		}
	}
	onInstance := google.ReadIdentity(googleToken(pinnedAccount, true, cloudProject, instanceName))
	onNone := google.ReadIdentity(googleToken(poolAccount, true, "", ""))
	for _, subject := range []string{
		google.MachineSubject(onInstance, boxOne),
		google.MachineSubject(onNone, boxOne),
		"system:serviceaccount:example-ns:example-worker",
		"signin:" + person,
		"signin:|" + pinnedAccount + "#" + boxOne,
		"",
	} {
		if got, _ := p.ReadSubject(subject); got.Kind == identity.SubjectSignIn {
			t.Errorf("ReadSubject(%q) = %+v; want no sign-in: it is a subject of another kind", subject, got)
		}
	}
}

func TestReadSubjectReadsEveryShapeAsBefore(t *testing.T) {
	p := listed(t)
	signInRead := func(account string) identity.Subject {
		return identity.Subject{Kind: identity.SubjectSignIn, Account: identity.Account{Kind: google.Kind, Address: account}, Principal: "google:" + account}
	}
	for _, c := range []struct {
		subject string
		want    identity.Subject
		claimed bool
	}{
		{subject: "signin:ada@example.com|" + pinnedAccount + "#tp", want: signInRead(pinnedAccount), claimed: true},
		{subject: "signin:ada@example.com", claimed: false},
		{subject: "signin:|" + pinnedAccount + "#tp", claimed: false},
		{subject: "signin:ada@example.com|#tp", claimed: false},
		{subject: "signin:ada@example.com|" + pinnedAccount, claimed: false},
		{subject: pinnedAccount + "@" + cloudProject + "/example-zone-a/1#tp", want: machineRead(pinnedAccount), claimed: true},
		{subject: pinnedAccount + "#tp", want: machineRead(pinnedAccount), claimed: true},
		{subject: "acct@proj/zone/1", claimed: false},
		{subject: "#tp", claimed: false},
		{subject: "", claimed: false},
		{subject: "system:serviceaccount:example-ns:example-worker", claimed: false},
		{subject: "a@b#tp", want: machineRead("a@b"), claimed: true},
		{subject: "@zone/1#tp", want: machineRead("@zone/1"), claimed: true},
	} {
		if got, claimed := p.ReadSubject(c.subject); got != c.want || claimed != c.claimed {
			t.Errorf("ReadSubject(%q) = %+v, %t; want %+v, %t", c.subject, got, claimed, c.want, c.claimed)
		}
	}
}

func TestTheLauncherSubjectIsTodaysSpelling(t *testing.T) {
	p := listed(t)
	onInstance := googleToken(pinnedAccount, true, cloudProject, instanceName)
	subject, host := p.LauncherSubject(identity.Trade{TokenType: google.SubjectTokenType, Subject: onInstance}, exchangeClaims(), "tp")
	if want := pinnedAccount + "@" + cloudProject + "/example-zone-a/1234567890#tp"; subject != want || host != cloudProject+"/example-zone-a/"+instanceName {
		t.Errorf("LauncherSubject(a machine on an instance) = %q, %q; want %q and the instance", subject, host, want)
	}
	onNone := googleToken(poolAccount, true, "", "")
	if subject, host := p.LauncherSubject(identity.Trade{TokenType: google.SubjectTokenType, Subject: onNone}, exchangeClaims(), "tp"); subject != poolAccount+"#tp" || host != poolAccount {
		t.Errorf("LauncherSubject(a machine on no instance) = %q, %q; want %s#tp and the account", subject, host, poolAccount)
	}
	claims := exchangeClaims()
	claims.Person, claims.Actor = person, pinnedAccount
	trade := identity.Trade{TokenType: google.PersonTokenType, Subject: personToken(person, true, signInDomain), Actor: onInstance}
	if subject, host := p.LauncherSubject(trade, claims, "tp"); subject != "signin:"+person+"|"+pinnedAccount+"#tp" || host != cloudProject+"/example-zone-a/"+instanceName {
		t.Errorf("LauncherSubject(a sign-in) = %q, %q; want the sign-in's subject and the machine's instance", subject, host)
	}
}

// The first two rows read back what LauncherSubject wrote. Controls: read the host without the
// subject, and the machine rows beside another host answer that host's project; take a host of any
// shape, and the rows after them answer its first part.
func TestCloudProjectIsWhatTheSubjectAndHostBothProve(t *testing.T) {
	p := listed(t)
	onVM := googleToken(pinnedAccount, true, cloudProject, instanceName)
	machineSubject, machineHost := p.LauncherSubject(identity.Trade{TokenType: google.SubjectTokenType, Subject: onVM}, exchangeClaims(), "tp")
	claims := exchangeClaims()
	claims.Person, claims.Actor = person, pinnedAccount
	signIn, signInHost := p.LauncherSubject(identity.Trade{TokenType: google.PersonTokenType, Subject: personToken(person, true, signInDomain), Actor: onVM}, claims, "tp")
	for _, c := range []struct{ name, subject, host, want string }{
		{"a machine on a VM", machineSubject, machineHost, cloudProject},
		{"a person signed in on a VM", signIn, signInHost, cloudProject},
		{"a machine beside a host of another project", machineSubject, "other-project/example-zone-a/" + instanceName, ""},
		{"a machine beside a host of another zone", machineSubject, cloudProject + "/example-zone-b/" + instanceName, ""},
		{"a machine that proved no VM beside a VM's host", poolAccount + "#tp", machineHost, ""},
		{"a sign-in on a machine that proved no VM", signIn, pinnedAccount, ""},
		{"no host", signIn, "", ""},
		{"two parts", signIn, cloudProject + "/example-zone-a", ""},
		{"four parts", signIn, signInHost + "/extra", ""},
		{"no project", signIn, "/example-zone-a/" + instanceName, ""},
		{"no zone", signIn, cloudProject + "//" + instanceName, ""},
		{"no instance", signIn, cloudProject + "/example-zone-a/", ""},
	} {
		if got := p.CloudProject(c.subject, c.host); got != c.want {
			t.Errorf("%s: CloudProject(%q, %q) = %q, want %q", c.name, c.subject, c.host, got, c.want)
		}
	}
}
