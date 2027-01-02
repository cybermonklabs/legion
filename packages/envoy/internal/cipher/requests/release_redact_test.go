package requests

import (
	"encoding/json"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/redact/credentials/credentialstest"
)

// shaped joins parts into one fixture value. Each fixture is written in pieces so no line of this
// file holds a whole credential field next to its value for a scanner to report, and each holds no
// real credential.
func shaped(parts ...string) string { return strings.Join(parts, "") }

// TestCommandAuditMasksCredentialsFromOtherSources: a release redacts a credential that no value
// it handed out holds — a bare token, a password assigned to a name, the cookie a curl reads — and
// keeps a branch named for an issue as written.
func TestCommandAuditMasksCredentialsFromOtherSources(t *testing.T) {
	t.Parallel()
	const target = "https://app.example/status?page=2"
	secret := shaped("ds", "p_", strings.Repeat("abCdEf1", 6), "z")
	for _, tc := range []struct {
		name          string
		command, want []string
	}{
		{"bare token", []string{"tool", secret}, []string{"tool", "[redacted]"}},
		{"assigned password", []string{"tool", "DB_PASS" + "=demo"}, []string{"tool", "DB_PASS=[redacted]"}},
		{"curl cookie", []string{"curl", "-sb", "sid=demo", target}, []string{"curl", "-sb", "[redacted]", target}},
		{"git branch", []string{"git", "checkout", "-b", "topic/ACME-12"}, []string{"git", "checkout", "-b", "topic/ACME-12"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := loggedCommand(tc.command, nil); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("logged argument lengths %v, want %v", argLengths(got), argLengths(tc.want))
			}
		})
	}
}

// TestACommandHoldingAKnownCredentialShapeIsRedacted: a release redacts a credential wherever it
// came from — a token an earlier release minted, a key the session read from somewhere else —
// since the values this release handed out are not the only ones a command can hold, and it keeps
// the rest of the argument: a header's name and scheme, an assignment's name, a URL around its
// userinfo. In an argument as long as one the client's cut ended, the last word goes too, since
// the cut may have run through a credential no rule finds until it is whole; one that ends in a
// blank loses nothing. Each of two credentials with nothing between them is redacted. Text that
// only begins like a credential, away from the cut, is left as written.
func TestACommandHoldingAKnownCredentialShapeIsRedacted(t *testing.T) {
	t.Parallel()
	github := credentialstest.SecretOf("a GitHub token")
	aws := credentialstest.SecretOf("an AWS access key id")
	google := credentialstest.SecretOf("a Google OAuth access token")
	pem := credentialstest.SecretOf("a PEM private key")
	classic := shaped("gh", "p_", strings.Repeat("NotASecret", 4)[:36])
	installation := shaped("gh", "s_", strings.Repeat("NotASecret", 4)[:36])
	anthropic := shaped("sk", "-ant-", "oat01-NotASecret_NotA-Secret")
	pemBlock := shaped("-----BEGIN ", "RSA PRIVATE KEY-----\n", "NotASecret\n", "-----END RSA PRIVATE KEY-----")
	tailscale := shaped("ts", "key-", "api-kNotASecret0CNTRL-NotASecret")
	dispatch := shaped("ds", "p_", strings.Repeat("NotA_Secret-", 4)[:43])
	jwt := shaped("ey", "JhbGciOiJFUzI1NiJ9", ".", "eyJub3RlIjoiTm90QVNlY3JldCJ9", ".", strings.Repeat("NotA_Secret-", 8)[:86])
	const opening = ` password="`
	const visibleWords = "correct horse "
	prefix := strings.Repeat("a", record.MaxCommandArgumentBytes-len(opening)-len(visibleWords)) + opening
	for _, row := range []struct {
		name          string
		command, want []string
	}{
		{"a GitHub token in a header", []string{"curl", "-H", "Authorization: token " + github}, []string{"curl", "-H", "Authorization: token [redacted]"}},
		{"a Google access token in git's header", []string{"git", "-c", "http.extraheader=Authorization: Bearer " + google}, []string{"git", "-c", "http.extraheader=Authorization: Bearer [redacted]"}},
		{"a token and a password as a clone URL's user and password", []string{"git", "clone", "https://" + github + ":x-oauth-basic@github.com/o/r.git"},
			[]string{"git", "clone", "https://[redacted]@github.com/o/r.git"}},
		{"an AWS access key id", []string{"env", "AWS_ACCESS_KEY_ID=" + aws}, []string{"env", "AWS_ACCESS_KEY_ID=[redacted]"}},
		{"an Anthropic token", []string{"curl", "-H", "Authorization: Bearer " + anthropic}, []string{"curl", "-H", "Authorization: Bearer [redacted]"}},
		{"an Anthropic token the cut ran through", []string{"echo", strings.Repeat("word ", 50) + anthropic[:7]}, []string{"echo", strings.Repeat("word ", 50) + "[redac"}},
		{"a Dispatch agent token", []string{"curl", "-H", "Authorization: Bearer " + dispatch}, []string{"curl", "-H", "Authorization: Bearer [redacted]"}},
		{"a Dispatch agent token the cut ran through", []string{"echo", strings.Repeat("word ", 48) + dispatch}, []string{"echo", strings.Repeat("word ", 48) + "[redacted]"}},
		{"a PEM private key", []string{"sh", "-c", "key=" + pem + " tail"}, []string{"sh", "-c", "key=[redacted] tail"}},
		{"a PEM private key a cut ended before its END line", []string{"printf", pem[:100]}, []string{"printf", "[redacted]"}},
		{"a GitHub token the cut ran through", []string{"echo", strings.Repeat("word ", 50) + github[:6]}, []string{"echo", strings.Repeat("word ", 50) + "[redac"}},
		{"a quoted password cut at a blank", []string{"sh", "-c", prefix + visibleWords + `battery staple"`},
			[]string{"sh", "-c", prefix + "[redacted]"}},
		{"control: an argument of the cut's length that ends in a blank", []string{"echo", strings.Repeat("word ", 51)}, []string{"echo", strings.Repeat("word ", 51)}},
		{"text that only begins like a credential", []string{"echo", "ghp_short", "AKIA", "xoxb", "ya29", "tskey", "sk-ant", "dsp_short"}, []string{"echo", "ghp_short", "AKIA", "xoxb", "ya29", "tskey", "sk-ant", "dsp_short"}},
		{"a signed JWT", []string{"curl", "-H", "Authorization: Bearer " + jwt, "https://example.com/v1.2/a?token=" + jwt + "&page=2"},
			[]string{"curl", "-H", "Authorization: Bearer [redacted]", "https://example.com/v1.2/a?token=[redacted]&page=2"}},
		{"a signed JWT the cut ran through, in its signature, its claims, after its header and in its header",
			[]string{strings.Repeat("word ", 39) + jwt, strings.Repeat("word ", 45) + jwt, strings.Repeat("word ", 47) + jwt, strings.Repeat("word ", 48) + jwt, strings.Repeat("word ", 50) + jwt},
			[]string{strings.Repeat("word ", 39) + "[redacted]", strings.Repeat("word ", 45) + "[redacted]", strings.Repeat("word ", 47) + "[redacted]", strings.Repeat("word ", 48) + "[redacted]", strings.Repeat("word ", 50) + "[redac"}},
		{"text that only begins like a signed JWT", []string{"jq", ".publicKeyJwk.kty.value", "--cursor=eyJwYWdlIjozfQ"}, []string{"jq", ".publicKeyJwk.kty.value", "--cursor=eyJwYWdlIjozfQ"}},
		{"a signed JWT directly before a PEM private key", []string{"printf", jwt + pemBlock}, []string{"printf", "[redacted]"}},
		{"a Tailscale token directly before a PEM private key", []string{"printf", tailscale + pemBlock}, []string{"printf", "[redacted]"}},
		{"two credentials of one shape with nothing between them", []string{"printf", classic + installation, jwt[:110] + jwt[:110]}, []string{"printf", "[redacted]", "[redacted]"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := loggedCommand(row.command, nil); !reflect.DeepEqual(got, row.want) {
				t.Errorf("logged %d arguments; argument by argument, want %q, got lengths %v", len(got), row.want, argLengths(got))
				for i := range min(len(got), len(row.want)) {
					if got[i] != row.want[i] && !strings.Contains(row.want[i], "[red") {
						t.Errorf("argument %d is %q, want %q", i, got[i], row.want[i])
					}
				}
			}
		})
	}
}

// TestTheArgumentACurlReadsAsACredentialIsRedacted: a release redacts the argument a curl reads as
// a cookie, a user and password, a proxy with its user and password, a client certificate with its
// password, a passphrase or TLS password, or a bearer token, which no rule of the detector finds in
// an argument alone: the one after -b, --cookie, -u, --user, -U, --proxy-user, -x, --proxy,
// --preproxy, -E, --cert, --pass, --proxy-pass, --tlspassword or --oauth2-bearer, or a prefix curl
// reads as one (--oauth2, --proxy-us), or after a cluster of short options that ends in b, u, U, E
// or x, and an argument that holds the value itself (-bsid=…, --user=…, --cert=…). A header after
// -H, split from its option the same way, is redacted by the detector's header rules. The controls
// are the -b of git, curl options that take no credential (-o, -c, --cookie-jar, --cert-type and
// --proxy-header among them), and a curl's other arguments, which stay as written.
func TestTheArgumentACurlReadsAsACredentialIsRedacted(t *testing.T) {
	t.Parallel()
	cookie := shaped("sid=", "q7Wm2Kx9", "Lp4Rt8Vz", "N3hYc6Bd")
	login := shaped("deploy:", "Vq8mZt2", "Lk5")
	bearer := shaped("Xk29", "Lm7Qa4", "Zr81Vw")
	const url = "https://app.example/api"
	const attachedCookie = "Cookie: sid=" + "demoonly"
	const publicHeader = "-HAccept: application/json"
	for _, row := range []struct {
		name          string
		command, want []string
	}{
		{"curl -b", []string{"curl", "-b", cookie, url}, []string{"curl", "-b", "[redacted]", url}},
		{"curl --cookie", []string{"curl", "--cookie", cookie, url}, []string{"curl", "--cookie", "[redacted]", url}},
		{"curl -sb", []string{"curl", "-sb", cookie, url}, []string{"curl", "-sb", "[redacted]", url}},
		{"curl -b with its value attached", []string{"curl", "-b" + cookie, url}, []string{"curl", "[redacted]", url}},
		{"curl -u", []string{"curl", "-u", login, url}, []string{"curl", "-u", "[redacted]", url}},
		{"curl --user=", []string{"curl", "--user=" + login, url}, []string{"curl", "[redacted]", url}},
		{"curl -U", []string{"curl", "-U", login, url}, []string{"curl", "-U", "[redacted]", url}},
		{"curl --oauth2-bearer", []string{"curl", "--oauth2-bearer", bearer, url}, []string{"curl", "--oauth2-bearer", "[redacted]", url}},
		{"curl --pass", []string{"curl", "--cert", "client.pem", "--pass", login, url}, []string{"curl", "--cert", "[redacted]", "--pass", "[redacted]", url}},
		{"curl -E", []string{"curl", "-E", "client.pem:" + login, url}, []string{"curl", "-E", "[redacted]", url}},
		{"curl --cert=", []string{"curl", "--cert=client.pem:" + login, url}, []string{"curl", "[redacted]", url}},
		{"curl --tlspassword", []string{"curl", "--tlsuser", "deploy", "--tlspassword", login, url},
			[]string{"curl", "--tlsuser", "deploy", "--tlspassword", "[redacted]", url}},
		{"curl --proxy-pass", []string{"curl", "--proxy-pass", login, url}, []string{"curl", "--proxy-pass", "[redacted]", url}},
		{"curl -x", []string{"curl", "-x", login + "@proxy.example:8080", url}, []string{"curl", "-x", "[redacted]", url}},
		{"curl --proxy", []string{"curl", "--proxy", login + "@proxy.example:8080", url}, []string{"curl", "--proxy", "[redacted]", url}},
		{"curl --preproxy", []string{"curl", "--preproxy", login + "@socks.example:1080", url}, []string{"curl", "--preproxy", "[redacted]", url}},
		{"curl --oauth2, an abbreviation", []string{"curl", "--oauth2", bearer, url}, []string{"curl", "--oauth2", "[redacted]", url}},
		{"curl --proxy-us, an abbreviation", []string{"curl", "--proxy-us", login, url}, []string{"curl", "--proxy-us", "[redacted]", url}},
		{"curl --proxy-u, a shorter abbreviation", []string{"curl", "--proxy-u", login, url}, []string{"curl", "--proxy-u", "[redacted]", url}},
		{"curl --oauth2=, an abbreviation", []string{"curl", "--oauth2=" + bearer, url}, []string{"curl", "[redacted]", url}},
		{"curl -u after a cluster that ends in x", []string{"curl", "-oindex", "-u", login, url}, []string{"curl", "-oindex", "[redacted]", "[redacted]", url}},
		{"a curl named by its path after sudo", []string{"sudo", "/usr/bin/curl", "-b", cookie, url}, []string{"sudo", "/usr/bin/curl", "-b", "[redacted]", url}},
		{"curl -H Authorization", []string{"curl", "-H", "Authorization: Bearer " + bearer, url},
			[]string{"curl", "-H", "Authorization: Bearer [redacted]", url}},
		{"curl --header Cookie", []string{"curl", "--header", "Cookie: " + cookie, url}, []string{"curl", "--header", "Cookie: [redacted]", url}},
		{"curl -H with Cookie attached", []string{"curl", "-H" + attachedCookie, url}, []string{"curl", "-HCookie: [redacted]", url}},
		{"curl -sH with Cookie attached", []string{"curl", "-sH" + attachedCookie, url}, []string{"curl", "-sHCookie: [redacted]", url}},
		{"control: curl -H with Accept attached", []string{"curl", publicHeader, url}, []string{"curl", publicHeader, url}},
		{"control: the -b of git", []string{"git", "checkout", "-b", "fix/session-cookie"}, []string{"git", "checkout", "-b", "fix/session-cookie"}},
		{"control: a curl option that takes no credential", []string{"curl", "-sSLo", "out.bin", url}, []string{"curl", "-sSLo", "out.bin", url}},
		{"control: curl -s -o", []string{"curl", "-s", "-o", "out.bin", url}, []string{"curl", "-s", "-o", "out.bin", url}},
		{"control: curl --cookie-jar", []string{"curl", "--cookie-jar", "jar.txt", url}, []string{"curl", "--cookie-jar", "jar.txt", url}},
		{"control: curl -c", []string{"curl", "-c", "jar.txt", url}, []string{"curl", "-c", "jar.txt", url}},
		{"control: curl --user-agent", []string{"curl", "--user-agent", "theorem-bot/1.0", "https://dispatch.theorem.dev/api/v1/issues/INFRA-4192"},
			[]string{"curl", "--user-agent", "theorem-bot/1.0", "https://dispatch.theorem.dev/api/v1/issues/INFRA-4192"}},
		{"control: curl --cert-type", []string{"curl", "--cert-type", "PEM", url}, []string{"curl", "--cert-type", "PEM", url}},
		{"control: curl --proxy-header", []string{"curl", "--proxy-header", "X-Trace: 1", url}, []string{"curl", "--proxy-header", "X-Trace: 1", url}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := loggedCommand(row.command, nil); !reflect.DeepEqual(got, row.want) {
				t.Errorf("logged %q, want %q", got, row.want)
			}
		})
	}
}

// argLengths names each argument by its length alone, so a failure prints no part of a fixture
// credential that was left in it.
func argLengths(args []string) []int {
	lengths := make([]int, len(args))
	for i, arg := range args {
		lengths[i] = len(arg)
	}
	return lengths
}

// TestATailscaleTokenOfAnEarlierReleaseIsRedacted: a session that still holds a Tailscale token
// runs a later release with it on its command line. That release hands out another value, so only
// the token's shape tells that it is a secret. No part of it is recorded, in full or where the cut
// of a long argument runs through it.
func TestATailscaleTokenOfAnEarlierReleaseIsRedacted(t *testing.T) {
	t.Parallel()
	const other = "not-a-secret-value-0001"
	token := shaped("ts", "key-", "api-kNotASecret0CNTRL-NotASecret")
	m, enr, key, _ := newFixture(t)
	retag(t, m, policytest.Secret("OTHER_KEY", fixtureOperator, policy.TierAgent, other))
	_, grantID := grantOf(t, m, enr, key, "read the devices", "OTHER_KEY")
	command := []string{"curl", "-H", "Authorization: Bearer " + token, "--key=" + other,
		strings.Repeat("word ", 48) + token, strings.Repeat("word ", 50) + token}
	if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{Command: command}); err != nil {
		t.Fatalf("Values: %v", err)
	}
	want := []string{"curl", "-H", "Authorization: Bearer [redacted]", "--key=[redacted]",
		strings.Repeat("word ", 48) + "[redacted]", strings.Repeat("word ", 50) + "[redac"}
	if got := loggedCommandOf(t, m, grantID); !reflect.DeepEqual(got, want) {
		t.Errorf("the row's command has argument lengths %v, want %v", argLengths(got), argLengths(want))
	}
}

// TestAHandedOutValueIsRedactedOnceAndOnlyWhenLongEnough: two handed-out values that overlap in
// one argument are redacted as one run, leaving no tail of either; a value shorter than eight
// bytes is not redacted, since marking every place its few bytes occur would garble the command
// and show the value by where the marks land; and a value the client's cut ran through, which
// reaches the broker as the start of the value at the end of an argument cut to 256 bytes, leaves
// no part of that start behind, a value of several words among them, whose start is more than the
// cut's last word.
func TestAHandedOutValueIsRedactedOnceAndOnlyWhenLongEnough(t *testing.T) {
	t.Parallel()
	const value = "v7c1e9a2-stored-0123456789abcdef"
	const passphrase = "correct horse battery staple"
	for _, row := range []struct {
		name                  string
		values, command, want []string
	}{
		{"two values that overlap", []string{"abcdefghij", "efghijklmn"}, []string{"abcdefghijklmn!"}, []string{"[redacted]!"}},
		{"a value shorter than eight bytes", []string{"e"}, []string{"echo", "hello"}, []string{"echo", "hello"}},
		{"a value the client's cut ran through", []string{value}, []string{"echo", strings.Repeat("a", 247) + " " + value[:8]}, []string{"echo", strings.Repeat("a", 247) + " [redacte"}},
		{"a value of several words the client's cut ran through", []string{passphrase}, []string{"echo", strings.Repeat("a", 240) + " " + passphrase[:15]},
			[]string{"echo", strings.Repeat("a", 240) + " [redacted]"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := loggedCommand(row.command, row.values); !reflect.DeepEqual(got, row.want) {
				t.Errorf("logged %q, want %q", got, row.want)
			}
		})
	}
}

// TestALargeCommandCostsTheRedactionNoMoreThanItRecords: a session writes its own body, up to the
// broker's 1 MiB cap, and the redaction runs on every release of it. The redaction is handed each
// argument already cut to the 256 bytes a release records, never the whole argument, so a command
// of 40 arguments of 32 KiB costs it no more than one of 32 arguments of 256 bytes; the rule at
// the cut catches a value that crosses byte 256. The bytes the redaction is handed are counted,
// which no machine's speed changes.
// If this test fails because it is brittle, delete it.
func TestALargeCommandCostsTheRedactionNoMoreThanItRecords(t *testing.T) {
	t.Parallel()
	const value = "v7c1e9a2-stored-0123456789abcdef"
	words := strings.Repeat("abc ", 64)
	command := repeated(40, strings.Repeat(words, 128))
	command[1] = strings.Repeat("abc ", 62) + "a " + value + strings.Repeat("b", 32<<10)
	scanned := 0
	got := redactCommand(command, []string{value}, func(arg string, values []string) string {
		scanned += len(arg)
		return redactArgument(arg, values)
	})
	if limit := record.MaxCommandArguments * record.MaxCommandArgumentBytes; scanned > limit {
		t.Errorf("the redaction was handed %d bytes of a %d-byte command, want at most %d: what a release records", scanned, 40*(32<<10), limit)
	}
	if want := strings.Repeat("abc ", 62) + "a [redac"; len(got) != record.MaxCommandArguments || got[0] != words || got[1] != want {
		t.Errorf("logged %d arguments, the first two %d and %d bytes; want 32, 64 words of abc, then 62 and the marker's start", len(got), len(got[0]), len(got[1]))
	}
}

// TestACommandHoldingEachShapeOfCredentialIsRedacted: a release records no piece of a credential,
// for each shape of credentialstest, whatever its source, as one argument of a command. Each near
// miss, which the detector does not find, is recorded as written, unless it is a credential of a
// form of credentialform: those forms go by a token's prefix and length alone, so a near miss of
// the detector's rule can still be one, and then the record hides it.
func TestACommandHoldingEachShapeOfCredentialIsRedacted(t *testing.T) {
	t.Parallel()
	for _, shape := range credentialstest.Shapes() {
		t.Run(shape.Name, func(t *testing.T) {
			logged := loggedCommand([]string{"sh", "-c", shape.Text}, nil)
			for i, piece := range shape.Pieces() {
				if strings.Contains(logged[2], piece) {
					t.Errorf("the record holds piece %d of the secret, in an argument of %d bytes", i, len(logged[2]))
				}
			}
			if shape.NearMiss == "" {
				return
			}
			got := loggedCommand([]string{"sh", "-c", shape.NearMiss}, nil)
			if credentialform.Spans(shape.NearMiss) != nil {
				if got[2] == shape.NearMiss {
					t.Errorf("the near miss holds a credential of a form of credentialform but is recorded as written, %q", shape.NearMiss)
				}
				return
			}
			if got[2] != shape.NearMiss {
				t.Errorf("the near miss is recorded as %q, want it as written, %q", got[2], shape.NearMiss)
			}
		})
	}
}

// TestACommandOfReadableTextIsRecordedAsWritten: a release records each text of
// credentialstest.Readable, a commit SHA and a Dispatch key among them, as the session wrote it,
// both as one argument and as an argument vector of its words (dispatch read --key=ACME-4192).
func TestACommandOfReadableTextIsRecordedAsWritten(t *testing.T) {
	t.Parallel()
	for _, text := range credentialstest.Readable() {
		if got := loggedCommand([]string{"sh", "-c", text}, nil); got[2] != text {
			t.Errorf("the record holds %q, want %q", got[2], text)
		}
		words := strings.Fields(text)
		if got := loggedCommand(words, nil); !reflect.DeepEqual(got, words) {
			t.Errorf("the record holds %q, want %q", got, words)
		}
	}
}

// TestARedactionOfAMebibyteCommandTakesWellUnderASecond: a session's whole body is at most 1 MiB,
// and a command of 32 arguments of that much text, made to cost a scan the most, one run of short
// Slack-shaped words, is redacted in well under a second. The redaction runs in a goroutine, so
// one that takes far longer fails at the second, not at the package's deadline.
func TestARedactionOfAMebibyteCommandTakesWellUnderASecond(t *testing.T) {
	t.Parallel()
	unit := strings.Join([]string{"xo", "xb-a."}, "")
	command := repeated(record.MaxCommandArguments, strings.Repeat(unit, (1<<20)/len(unit)+1)[:1<<20])
	done := make(chan struct{})
	go func() {
		loggedCommand(command, nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatalf("the redaction of 32 arguments of 1 MiB took more than a second")
	}
}

// TestTheRedactionOfAnArgumentAllocatesNoMoreForManyMatches: a stored JSON value can hold one string
// many times, or many strings that overlap in one argument, and each release redacts 32 arguments.
// What the redaction of one argument allocates for its values is bounded by the argument's length,
// whatever number of values match in it and at whatever number of places. The count is over the
// redaction of the same argument with no values, which is what the credential detector allocates
// for it, after a first redaction that builds the detector once for the process.
//
//nolint:paralleltest // it reads the whole process's heap statistics (runtime.ReadMemStats, TotalAlloc) around the redaction, which every goroutine's allocations count in.
func TestTheRedactionOfAnArgumentAllocatesNoMoreForManyMatches(t *testing.T) {
	var differing strings.Builder
	for i := range record.MaxCommandArgumentBytes / 4 {
		fmt.Fprintf(&differing, "%04x", i*1031)
	}
	var overlapping []string
	for from := range differing.Len() {
		for to := from + minRedactedBytes; to <= differing.Len(); to++ {
			overlapping = append(overlapping, differing.String()[from:to])
		}
	}
	for _, row := range []struct {
		name, arg string
		values    []string
	}{
		{"1,024 equal values", strings.Repeat("a", record.MaxCommandArgumentBytes), repeated(1024, strings.Repeat("a", minRedactedBytes))},
		{"every run of eight bytes or more of the argument", differing.String(), overlapping},
	} {
		t.Run(row.name, func(t *testing.T) {
			redactArgument(row.arg, nil)
			var before, between, after runtime.MemStats
			runtime.ReadMemStats(&before)
			redactArgument(row.arg, nil)
			runtime.ReadMemStats(&between)
			got := redactArgument(row.arg, row.values)
			runtime.ReadMemStats(&after)
			detector := between.TotalAlloc - before.TotalAlloc
			if allocated := after.TotalAlloc - between.TotalAlloc; allocated > detector+64<<10 {
				t.Errorf("the redaction of %d bytes by %d values allocated %d bytes, %d with no values; want at most 64 KiB more", len(row.arg), len(row.values), allocated, detector)
			}
			if got != "[redacted]" {
				t.Errorf("the argument is redacted as %q; want one mark", got)
			}
		})
	}
}

// TestAStoredJSONValueIsRedactedLeafByLeaf: a stored value that is a JSON document — a database
// login, an AWS key pair — is redacted string by string, every string of eight or more bytes at
// any depth, since a command takes the fields apart and never holds the whole document. Shorter
// strings, such as a user name or a host, are left as written. Each value stands alone in an
// argument, where no rule of the credential detector reads it, so the values alone redact it.
// (The values are fixtures.)
func TestAStoredJSONValueIsRedactedLeafByLeaf(t *testing.T) {
	t.Parallel()
	const password = "not-a-secret-pw-0001"
	const secretKey = "not-a-secret/aws+secret/key/0000000000"
	accessKey := shaped("AK", "IA", "NOTASECRET000000")
	m, enr, key, _ := newFixture(t)
	passwordField, secretKeyField := shaped("pass", "word"), shaped("secret_", "access_key")
	retag(t, m,
		policytest.Secret("DB_LOGIN", fixtureOperator, policy.TierAgent,
			`{"username":"app","auth":{"`+passwordField+`":"`+password+`"},"host":"db"}`),
		policytest.Secret("AWS_PAIR", fixtureOperator, policy.TierAgent,
			`{"access_key_id":"`+accessKey+`","`+secretKeyField+`":"`+secretKey+`"}`),
	)
	_, grantID := grantOf(t, m, enr, key, "migrate the schema", "AWS_PAIR", "DB_LOGIN")
	command := []string{"psql", "-U", "app", password, secretKey}
	if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{Command: command}); err != nil {
		t.Fatalf("Values: %v", err)
	}
	want := []string{"psql", "-U", "app", "[redacted]", "[redacted]"}
	if got := loggedCommandOf(t, m, grantID); !reflect.DeepEqual(got, want) {
		t.Errorf("the row's command has argument lengths %v, want %q", argLengths(got), want)
	}
}

// TestAGrantLogEventIsReadThroughTheDetector: the grant-log route's events have each credential in
// their free text replaced with [redacted] (RedactedGrantLogEvent): the request's reason and
// decision detail, and in the audit detail the reasons, the judge's answers at any depth and a
// release's call reason and command, which is read as a release reads one. An event with nothing
// to replace comes back as it was, its detail byte for byte in the order the database wrote it,
// and Redacted says which it was. A changed detail is encoded again with its keys in sorted order,
// and a number keeps its digits. Names, ids and decisions are left as stored. (The values are
// fixtures.)
func TestAGrantLogEventIsReadThroughTheDetector(t *testing.T) {
	t.Parallel()
	quoted := "auth=" + shaped("Xk29", "Lm7Qa4", "Zr81Vw") + ",mode=fast"
	hidden := "auth=" + credentialform.Mark + ",mode=fast"
	password := shaped("Zq81", "LmPw", "Hk3q")
	judged := func(raw string, redacted bool) store.GrantLogEvent {
		return store.GrantLogEvent{ID: 7, Kind: "request.judged", Actor: "broker", RequestID: "request-1", Raw: json.RawMessage(raw), Redacted: redacted}
	}
	used := func(raw string, redacted bool) store.GrantLogEvent {
		return store.GrantLogEvent{ID: 8, Kind: "grant.used", Actor: "session:enrollment-1", GrantID: "grant-1", Person: "ada", Reason: "publish the docs site", Raw: json.RawMessage(raw), Redacted: redacted}
	}
	clean := `{"calls": [{"key": "AUTO_TOKEN", "reason": "the docs site is its own", "verdict": "allow", "raw_answer": "ALLOW"}], "reason": "the request names its own repository", "verdict": "allow", "raw_answer": "ALLOW", "policy_revision": 12}`
	for _, row := range []struct {
		name        string
		event, want store.GrantLogEvent
	}{
		{
			"a judged row whose answers quote a credential",
			judged(`{"verdict":"deny","reason":"asked for `+quoted+`","raw_answer":"DENY: it quotes `+quoted+`","calls":[{"key":"AUTO_TOKEN","verdict":"deny","raw_answer":"`+quoted+`","error":"read `+quoted+`"}],"policy_revision":123456789012345678901234567890}`, false),
			judged(`{"calls":[{"error":"read `+hidden+`","key":"AUTO_TOKEN","raw_answer":"`+hidden+`","verdict":"deny"}],"policy_revision":123456789012345678901234567890,"raw_answer":"DENY: it quotes `+hidden+`","reason":"asked for `+hidden+`","verdict":"deny"}`, true),
		},
		{"a clean judged row", judged(clean, false), judged(clean, false)},
		{
			"a release whose call reason and command hold credentials",
			used(`{"names": ["AUTO_TOKEN"], "reason": "publish the docs site", "command": ["curl", "-u", "joe:`+password+`", "https://x.test"], "call_reason": "retry with `+quoted+`", "policy_revision": 12}`, false),
			used(`{"call_reason":"retry with `+hidden+`","command":["curl","-u","[redacted]","https://x.test"],"names":["AUTO_TOKEN"],"policy_revision":12,"reason":"publish the docs site"}`, true),
		},
		{
			"a clean release",
			used(`{"names": ["AUTO_TOKEN"], "reason": "publish the docs site", "command": ["make", "docs"], "policy_revision": 12}`, false),
			used(`{"names": ["AUTO_TOKEN"], "reason": "publish the docs site", "command": ["make", "docs"], "policy_revision": 12}`, false),
		},
		{
			"a denial's detail that names a secret whose name holds KEY",
			store.GrantLogEvent{ID: 10, Kind: "request.created", RequestID: "request-3", Detail: "LISTED_KEY: requester-not-listed; " + unexplainedDenial},
			store.GrantLogEvent{ID: 10, Kind: "request.created", RequestID: "request-3", Detail: "LISTED_KEY: requester-not-listed; " + unexplainedDenial},
		},
		{
			"a request whose reason and detail quote a credential",
			store.GrantLogEvent{ID: 9, Kind: "request.created", RequestID: "request-2", Approver: "ada", Reason: "deploy with " + quoted, Detail: "denied: it quotes " + quoted},
			store.GrantLogEvent{ID: 9, Kind: "request.created", RequestID: "request-2", Approver: "ada", Reason: "deploy with " + hidden, Detail: "denied: it quotes " + hidden, Redacted: true},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := RedactedGrantLogEvent(row.event)
			if string(got.Raw) != string(row.want.Raw) {
				t.Errorf("Raw = %s\nwant %s", got.Raw, row.want.Raw)
			}
			if got.Raw, row.want.Raw = nil, nil; !reflect.DeepEqual(got, row.want) {
				t.Errorf("RedactedGrantLogEvent = %+v, want %+v", got, row.want)
			}
		})
	}
}
