package oauth

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// TestARefusedNameSaysWhoHoldsItAndWhatToDo pins the hint of a held name for every kind of holder,
// each spelled by the function that spells its principal, so a spelling that changes kind fails
// here rather than reaching a caller as "another identity". A holder is named by its kind alone,
// never by its sign-in's credential id or its account, and by its person only where that is the
// claimant's own person: another person's address is not the claimant's to learn, and logins
// compare by the ASCII fold alone (fold.Login). A name the configuration holds goes to its entry
// alone; a name the claimant's own person holds under another identity is theirs to trade under as
// that identity, whatever the address's ASCII case; a person signed in on a machine of the account
// that holds a name is admitted under it at a trade where that machine's own trade would be granted, so the
// hint offers trading through the machine only where its gate did not refuse; and for every other
// holder there is only another name. Each hint says the holder keeps the name until SessionRetention
// after the last token minted under it.
func TestARefusedNameSaysWhoHoldsItAndWhatToDo(t *testing.T) {
	t.Parallel()
	const (
		name      = "ses_held"
		person    = "ada@example.com"
		stranger  = "grace@example.com"
		signIn    = "0b9a4f8e-6d1c-4a52-9a3e-7f2b1c0d9e8a"
		laterSign = "5c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
		machine   = "example-box@example-project.iam.gserviceaccount.com"
		account   = "system:serviceaccount:example-ns:example-worker"
	)
	ownPerson, ownSignIn := exchange.PersonPrincipal(person), oauthwire.ConsentedPrincipal(person, signIn)
	for _, c := range []struct {
		name     string
		holder   string
		fixed    bool
		claimant string
		// refusedActor is the claimant's own machine account where the gate refused it.
		refusedActor string
		want         string
	}{
		{name: "a name the configuration holds", holder: kubernetes.Principal(account), fixed: true, claimant: ownPerson,
			want: "The session name 'ses_held' belongs to another identity: the one the broker's configuration fixes it for. Ask under a name of your own."},
		{name: "the person's own sign-in on a machine, to their Dispatch sign-in", holder: ownPerson, claimant: ownSignIn,
			want: "The session name 'ses_held' belongs to another identity of ada@example.com: their sign-in on a machine or their machine login, which holds it until 90 days after the last token minted under it expires. Trade under it as that identity, or ask under a name of your own."},
		{name: "the person's Dispatch sign-in, to their sign-in on a machine", holder: ownSignIn, claimant: exchange.PersonPrincipal("Ada@Example.com"),
			want: "The session name 'ses_held' belongs to another identity of ada@example.com: one of their Dispatch sign-ins, which holds it until 90 days after the last token minted under it expires. Trade under it with that sign-in, or ask under a name of your own."},
		{name: "the person's Dispatch sign-in, to another of their Dispatch sign-ins", holder: ownSignIn, claimant: oauthwire.ConsentedPrincipal(person, laterSign),
			want: "The session name 'ses_held' belongs to another identity of ada@example.com: one of their Dispatch sign-ins, which holds it until 90 days after the last token minted under it expires. Trade under it with that sign-in, or ask under a name of your own."},
		{name: "another person's sign-in on a machine", holder: exchange.PersonPrincipal(stranger), claimant: ownPerson,
			want: "The session name 'ses_held' belongs to another identity: another person, who holds it until 90 days after the last token minted under it expires. Ask under a name of your own."},
		{name: "another person's Dispatch sign-in, to a machine", holder: oauthwire.ConsentedPrincipal(stranger, signIn), claimant: google.Principal(machine),
			want: "The session name 'ses_held' belongs to another identity: another person, who holds it until 90 days after the last token minted under it expires. Ask under a name of your own."},
		{name: "a Dispatch sign-in of a login Unicode folds onto the claimant's (U+017F long s)", holder: oauthwire.ConsentedPrincipal("\u017fam@example.com", signIn), claimant: exchange.PersonPrincipal("sam@example.com"),
			want: "The session name 'ses_held' belongs to another identity: another person, who holds it until 90 days after the last token minted under it expires. Ask under a name of your own."},
		{name: "a sign-in on a machine of a login Unicode folds onto the claimant's (U+212A Kelvin sign)", holder: exchange.PersonPrincipal("\u212aate@example.com"), claimant: exchange.PersonPrincipal("kate@example.com"),
			want: "The session name 'ses_held' belongs to another identity: another person, who holds it until 90 days after the last token minted under it expires. Ask under a name of your own."},
		{name: "a machine's own identity", holder: google.Principal(machine), claimant: ownSignIn,
			want: "The session name 'ses_held' belongs to another identity: a machine's own Google identity, which holds it until 90 days after the last token minted under it expires. Trade under it as that machine, or as a person signed in on that machine with `agent-secrets login`, or ask under a name of your own."},
		{name: "a machine's own identity, to a person through another machine the gate refused", holder: google.Principal(machine), claimant: ownPerson, refusedActor: "example-other@example-project.iam.gserviceaccount.com",
			want: "The session name 'ses_held' belongs to another identity: a machine's own Google identity, which holds it until 90 days after the last token minted under it expires. Trade under it as that machine, or as a person signed in on that machine with `agent-secrets login`, or ask under a name of your own."},
		{name: "a machine's own identity, to a person through that machine, which may not trade under it now", holder: google.Principal(machine), claimant: ownPerson, refusedActor: machine,
			want: "The session name 'ses_held' belongs to another identity: a machine's own Google identity, which holds it until 90 days after the last token minted under it expires and may not trade under it now. Ask under a name of your own."},
		{name: "a pod's account", holder: kubernetes.Principal(account), claimant: ownPerson,
			want: "The session name 'ses_held' belongs to another identity: a Kubernetes service account's pods, which hold it until 90 days after the last token minted under it expires. Ask under a name of your own."},
		{name: "a workflow", holder: github.Principal("example-org/example-repo", ".github/workflows/release.yaml", "refs/heads/main"), claimant: ownPerson,
			want: "The session name 'ses_held' belongs to another identity: a GitHub Actions workflow, which holds it until 90 days after the last token minted under it expires. Ask under a name of your own."},
		{name: "a workflow's results", holder: oauthwire.ResultPrincipal("example-org/example-repo", ".github/workflows/ci.yaml"), claimant: ownPerson,
			want: "The session name 'ses_held' belongs to another identity: a GitHub Actions workflow, which holds it until 90 days after the last token minted under it expires. Ask under a name of your own."},
		{name: "a principal of no kind this broker spells", holder: "someone", claimant: ownPerson,
			want: "The session name 'ses_held' belongs to another identity, which holds it until 90 days after the last token minted under it expires. Ask under a name of your own."},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := heldNameHint(&oauthstore.SessionHeldError{Session: name, Holder: c.holder, Fixed: c.fixed}, c.claimant, c.refusedActor)
			if got != c.want {
				t.Errorf("heldNameHint(%s held by %q, to %q) =\n%s\nwant\n%s", name, c.holder, c.claimant, got, c.want)
			}
			for _, secret := range []string{signIn, machine, account, stranger} {
				if strings.Contains(got, secret) {
					t.Errorf("the hint %q names %q", got, secret)
				}
			}
		})
	}
}
