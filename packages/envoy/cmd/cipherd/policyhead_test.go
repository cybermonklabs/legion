package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policyrev"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

var identityMemberNames = []string{"configuration_digest", "descriptor_version", "identity_version", "profile_file_digest",
	"profile_generation", "revision", "snapshot_digest", "validated_at", "validated_revision"}

const againstArg = "--" + policyHeadAgainstFlag

func headRun(t *testing.T, bin, databaseURL string, args ...string) (int, string, string) {
	t.Helper()
	var env []string
	if databaseURL != "" {
		env = []string{"BROKER_DATABASE_URL=" + databaseURL}
	}
	return runBinary(t, bin, env, append([]string{policyHeadCommand}, args...)...)
}

func printedHead(t *testing.T, bin, databaseURL string) string {
	t.Helper()
	code, stdout, stderr := headRun(t, bin, databaseURL)
	if code != 0 || stderr != "" || strings.Count(stdout, "\n") != 1 || !strings.HasSuffix(stdout, "\n") {
		t.Fatalf("broker policy-head = exit %d, stdout %q, stderr %q; want exit 0 and one line", code, stdout, stderr)
	}
	return stdout
}

func fixtureRevision(generation int64, owner string, started time.Time) policyrev.Candidate {
	snapshot := fmt.Sprintf(`{"audited":{"FIXTURE_KEY":{"owner":%q,"tier":"agent","requesters":"","max-grant":"0s","judge":0}}}`, owner)
	digest := func(text string) string {
		sum := sha256.Sum256([]byte(text))
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	return policyrev.Candidate{SnapshotDigest: digest(snapshot), ProfileGeneration: generation, ProfileFileDigest: digest("fixture profiles file"),
		ConfigurationDigest: digest("fixture configuration"), DescriptorVersion: 1, Snapshot: json.RawMessage(snapshot), Full: true, Started: started}
}

func seedHead(t *testing.T, first int64, candidates ...policyrev.Candidate) (string, *store.Store) {
	t.Helper()
	databaseURL := storetest.URL(t)
	st := openHeadStore(t, databaseURL)
	if first != 1 {
		if _, err := st.Pool.Exec(context.Background(), fmt.Sprintf(`alter table policy_revisions alter column revision restart with %d`, first)); err != nil {
			t.Fatalf("number the revisions from %d: %v", first, err)
		}
	}
	commitRevisions(t, st, candidates...)
	return databaseURL, st
}

func commitRevisions(t *testing.T, st *store.Store, candidates ...policyrev.Candidate) {
	t.Helper()
	head, err := store.ReadPolicyHead(context.Background(), st.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range candidates {
		candidate.Base = head.Revision
		if head, err = st.CommitPolicyRevision(context.Background(), candidate); err != nil {
			t.Fatalf("commit a fixture revision: %v", err)
		}
	}
}

func openHeadStore(t *testing.T, databaseURL string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

type headRow struct {
	Revision, SnapshotDigest, ProfileGeneration, ProfileFileDigest, ConfigurationDigest string
	DescriptorVersion                                                                   int
	ValidatedRevision                                                                   *string
	ValidatedAt                                                                         *time.Time
}

func readHeadRow(t *testing.T, st *store.Store, table string) headRow {
	t.Helper()
	var row headRow
	err := st.Pool.QueryRow(context.Background(), `select h.revision::text, r.snapshot_digest,
		r.profile_generation::text, r.profile_file_digest, r.configuration_digest, r.descriptor_version,
		h.validated_revision::text, h.validated_at from `+table+` h join policy_revisions r on r.revision = h.revision`).Scan(
		&row.Revision, &row.SnapshotDigest, &row.ProfileGeneration, &row.ProfileFileDigest, &row.ConfigurationDigest,
		&row.DescriptorVersion, &row.ValidatedRevision, &row.ValidatedAt)
	if err != nil {
		t.Fatalf("read the head row: %v", err)
	}
	return row
}

func identityObject(t *testing.T, line string) map[string]json.RawMessage {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &object); err != nil {
		t.Fatalf("the identity %q: %v", line, err)
	}
	return object
}

func identityText(t *testing.T, object map[string]json.RawMessage) string {
	t.Helper()
	data, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

func withMember(object map[string]json.RawMessage, member, value string) map[string]json.RawMessage {
	changed := maps.Clone(object)
	changed[member] = json.RawMessage(value)
	return changed
}

func wantReceipt(reference, head string, differs []string) string {
	result, names := "equal", "[]"
	if len(differs) > 0 {
		result, names = "differs", `["`+strings.Join(differs, `","`)+`"]`
	}
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(reference)
	return `{"comparison":"full","differs":` + names + `,"head":` + strings.TrimSuffix(head, "\n") + `,"reference":"` + quoted + `","result":"` + result + `"}` + "\n"
}

func sameContent(a, b policy.HeadIdentity) bool {
	return a.IdentityVersion == b.IdentityVersion && a.Revision == b.Revision && a.SnapshotDigest == b.SnapshotDigest &&
		a.ProfileGeneration == b.ProfileGeneration && a.ProfileFileDigest == b.ProfileFileDigest &&
		a.ConfigurationDigest == b.ConfigurationDigest && a.DescriptorVersion == b.DescriptorVersion
}

// If this test fails because it is brittle, delete it.
func TestPolicyHeadPrintsTheCommittedIdentity(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	t.Run("after a broker's boot and its full validation", func(t *testing.T) {
		database := storetest.URL(t)
		memory := emptyMemoryFile(t)
		broker := startBroker(t, brokerOptions{Binary: binary, Env: configurationBrokerEnv(t, database, withSettings(map[string]string{"BROKER_MEMORY_SECRETS_FILE": memory}))})
		adopted := adoptedIdentity(t, broker)
		broker.Terminate(t)
		broker.WaitExit(t, "SIGTERM")

		line := printedHead(t, binary, database)
		text := strings.TrimSuffix(line, "\n")
		members := identityObject(t, text)
		if names := slices.Sorted(maps.Keys(members)); !slices.Equal(names, identityMemberNames) {
			t.Fatalf("policy-head printed the members %v, want exactly %v", names, identityMemberNames)
		}
		canonical := jsontext.Value(text).Clone()
		if err := canonical.Canonicalize(); err != nil || string(canonical) != text {
			t.Fatalf("policy-head printed %s, not its RFC 8785 form %s (%v)", text, canonical, err)
		}
		for _, hidden := range []string{fixtureSettings["BROKER_SECRETS_PREFIX"], memory} {
			if strings.Contains(line, hidden) {
				t.Fatalf("policy-head printed %q, which holds the fixture's %q", line, hidden)
			}
		}

		row := readHeadRow(t, openHeadStore(t, database), "policy_head")
		if row.ValidatedRevision == nil || *row.ValidatedRevision != row.Revision || row.ValidatedAt == nil {
			t.Fatalf("the boot left the head %+v, want a full validation of its own revision", row)
		}
		want := map[string]string{
			"identity_version":     "1",
			"revision":             strconv.Quote(row.Revision),
			"snapshot_digest":      strconv.Quote(row.SnapshotDigest),
			"profile_generation":   strconv.Quote(row.ProfileGeneration),
			"profile_file_digest":  strconv.Quote(row.ProfileFileDigest),
			"configuration_digest": strconv.Quote(row.ConfigurationDigest),
			"descriptor_version":   strconv.Itoa(row.DescriptorVersion),
			"validated_revision":   strconv.Quote(*row.ValidatedRevision),
		}
		for member, value := range want {
			if string(members[member]) != value {
				t.Errorf("policy-head printed %s %s, want the head row's %s", member, members[member], value)
			}
		}
		var at string
		if err := json.Unmarshal(members["validated_at"], &at); err != nil || !strings.HasSuffix(at, "Z") {
			t.Fatalf("validated_at %s is no RFC 3339 UTC time (%v)", members["validated_at"], err)
		}
		if parsed, err := time.Parse(time.RFC3339Nano, at); err != nil || !parsed.Equal(*row.ValidatedAt) {
			t.Errorf("validated_at %s, want the head row's %s (%v)", at, row.ValidatedAt.UTC().Format(time.RFC3339Nano), err)
		}
		var printed policy.HeadIdentity
		if err := json.Unmarshal([]byte(text), &printed); err != nil {
			t.Fatal(err)
		}
		if !sameContent(printed, adopted) {
			t.Errorf("policy-head printed %+v; its revision and content members differ from the adoption line's %+v", printed, adopted)
		}
	})

	t.Run("at the bigint maximum", func(t *testing.T) {
		start := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
		maximum, st := seedHead(t, 1, fixtureRevision(math.MaxInt64, "ada@example.com", start))
		line := printedHead(t, binary, maximum)
		members := identityObject(t, line)
		if got := string(members["profile_generation"]); got != `"9223372036854775807"` {
			t.Fatalf("a head at generation 9223372036854775807 printed profile_generation %s, want that exact base-10 string", got)
		}
		var printed policy.HeadIdentity
		if err := json.Unmarshal([]byte(line), &printed); err != nil {
			t.Fatal(err)
		}
		if printed.ValidatedRevision == nil || *printed.ValidatedRevision != "1" || printed.ValidatedAt == nil || *printed.ValidatedAt != "2026-12-07T09:00:00Z" {
			t.Fatalf("the full commit printed the validation pair %v, %v; want 1 and 2026-12-07T09:00:00Z", printed.ValidatedRevision, printed.ValidatedAt)
		}
		reread := fixtureRevision(math.MaxInt64, "grace@example.com", start.Add(time.Minute))
		reread.Full = false
		commitRevisions(t, st, reread)
		members = identityObject(t, printedHead(t, binary, maximum))
		if string(members["revision"]) != `"2"` || string(members["validated_revision"]) != "null" || string(members["validated_at"]) != "null" {
			t.Fatalf("a head past its validated revision printed revision %s and the pair %s, %s; want 2, null and null",
				members["revision"], members["validated_revision"], members["validated_at"])
		}
	})
}

func TestPolicyHeadRefusesADatabaseWithNoHead(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	empty := storetest.URL(t)
	unreachable := "postgres://broker@" + testport.Refused(t) + "/broker?sslmode=disable"
	reference := writeTempFile(t, "identity.json", []byte(`{"configuration_digest":"sha256:cc","descriptor_version":1,"identity_version":1,"profile_file_digest":"sha256:bb","profile_generation":"0","revision":"1","snapshot_digest":"sha256:aa","validated_at":null,"validated_revision":null}`+"\n"))
	for _, row := range []struct {
		name, databaseURL string
		args              []string
		exit              int
		says              string
	}{
		{"an empty database", empty, nil, exitUnknown, "no policy head"},
		{"an empty database against a file", empty, []string{againstArg, reference}, exitUnknown, "no policy head"},
		{"an unreachable database", unreachable, nil, exitUnknown, "connect to Postgres"},
		{"an unreachable database against a file", unreachable, []string{againstArg, reference}, exitUnknown, "connect to Postgres"},
		{"no BROKER_DATABASE_URL", "", nil, 2, "BROKER_DATABASE_URL is required"},
		{"the removed password placeholder", "postgres://broker:${BROKER_DATABASE_PASSWORD}@" + testport.Refused(t) + "/broker", nil, 2, "names the removed ${BROKER_DATABASE_PASSWORD} placeholder"},
		{"an RDS IAM URL that verifies no host", "postgres://agent_secrets_broker@" + rdsTestHost + ":5432/agent_secrets?sslmode=require", nil, 2, "BROKER_DATABASE_URL signs in to " + rdsTestHost + " by RDS IAM token"},
		{"an argument", empty, []string{"extra"}, 2, "usage: broker policy-head"},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, stdout, stderr := headRun(t, binary, row.databaseURL, row.args...)
			if code != row.exit || stdout != "" || !strings.Contains(stderr, row.says) {
				t.Fatalf("policy-head %v = exit %d, stdout %q, stderr %q; want exit %d, nothing on stdout and %q", row.args, code, stdout, stderr, row.exit, row.says)
			}
		})
	}
}

func TestPolicyHeadComparesContentNotTheRevisionNumber(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	const low = 9007199254740992
	start := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	first, _ := seedHead(t, 1, fixtureRevision(low, "ada@example.com", start))
	copied, _ := seedHead(t, 41, fixtureRevision(low, "ada@example.com", start.Add(time.Hour)))
	higher, _ := seedHead(t, 1, fixtureRevision(low+1, "ada@example.com", start))

	reference := printedHead(t, binary, first)
	heads := map[string]string{"copied": printedHead(t, binary, copied), "higher": printedHead(t, binary, higher)}
	base := identityObject(t, reference)
	if copiedHead := identityObject(t, heads["copied"]); string(copiedHead["revision"]) != `"41"` || string(base["revision"]) != `"1"` ||
		string(copiedHead["validated_at"]) == string(base["validated_at"]) || string(copiedHead["snapshot_digest"]) != string(base["snapshot_digest"]) {
		t.Fatalf("the seeds printed %s and %s; want one snapshot at revisions 1 and 41, validated at different times", reference, heads["copied"])
	}
	changedAll := withMember(withMember(withMember(withMember(withMember(base,
		"snapshot_digest", `"sha256:0000"`), "profile_generation", `"9007199254740991"`), "profile_file_digest", `"sha256:1111"`),
		"configuration_digest", `"sha256:2222"`), "descriptor_version", `2`)
	indented, err := json.MarshalIndent(changedAll, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, file, head string
		differs          []string
	}{
		{"the same snapshot under another revision number", reference, "copied", nil},
		{"generations a double cannot tell apart", reference, "higher", []string{"profile_generation"}},
		{"a changed snapshot digest", identityText(t, withMember(base, "snapshot_digest", `"sha256:0000"`)), "copied", []string{"snapshot_digest"}},
		{"a changed profile generation", identityText(t, withMember(base, "profile_generation", `"9007199254740991"`)), "copied", []string{"profile_generation"}},
		{"a changed file digest", identityText(t, withMember(base, "profile_file_digest", `"sha256:1111"`)), "copied", []string{"profile_file_digest"}},
		{"a changed configuration digest", identityText(t, withMember(base, "configuration_digest", `"sha256:2222"`)), "copied", []string{"configuration_digest"}},
		{"a changed descriptor version", identityText(t, withMember(base, "descriptor_version", `2`)), "copied", []string{"descriptor_version"}},
		{"every content member changed, indented", string(indented) + "\n", "copied",
			[]string{"configuration_digest", "descriptor_version", "profile_file_digest", "profile_generation", "snapshot_digest"}},
		{"another revision and no validation in the file", identityText(t, withMember(withMember(withMember(base,
			"revision", `"7"`), "validated_revision", `null`), "validated_at", `null`)), "copied", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			file := writeTempFile(t, "identity.json", []byte(row.file))
			databaseURL := map[string]string{"copied": copied, "higher": higher}[row.head]
			code, stdout, stderr := headRun(t, binary, databaseURL, againstArg, file)
			want := 0
			if len(row.differs) > 0 {
				want = 1
			}
			if code != want {
				t.Fatalf("policy-head --against = exit %d, stderr %q; want exit %d, the content members %v differing", code, stderr, want, row.differs)
			}
			if receipt := wantReceipt(row.file, heads[row.head], row.differs); stdout != receipt {
				t.Fatalf("policy-head --against printed\n%s\nwant the receipt\n%s", stdout, receipt)
			}
			for _, member := range row.differs {
				if !strings.Contains(stderr, member) {
					t.Errorf("exit 1 without naming %s: %q", member, stderr)
				}
			}
			if want == 0 && stderr != "" {
				t.Errorf("an equal head wrote %q to stderr, want nothing", stderr)
			}
		})
	}
	t.Run("--compare", func(t *testing.T) {
		code, stdout, stderr := headRun(t, binary, copied, againstArg, writeTempFile(t, "identity.json", []byte(reference)), "--compare", "full")
		if code != 2 || stdout != "" || !strings.Contains(stderr, "usage: broker policy-head") {
			t.Fatalf("policy-head --against --compare full = exit %d, stdout %q, stderr %q; want exit 2, no receipt and the usage line", code, stdout, stderr)
		}
	})
}

func TestPolicyHeadWritesNothing(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	start := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	database, st := seedHead(t, 1, fixtureRevision(3, "ada@example.com", start))
	before := readHeadRow(t, st, "policy_head")
	reference := writeTempFile(t, "identity.json", []byte(printedHead(t, binary, database)))
	if code, _, stderr := headRun(t, binary, database, againstArg, reference); code != 0 {
		t.Fatalf("policy-head --against its own head = exit %d, stderr %q; want 0", code, stderr)
	}
	if after := readHeadRow(t, st, "policy_head"); after.Revision != before.Revision || *after.ValidatedRevision != *before.ValidatedRevision ||
		!after.ValidatedAt.Equal(*before.ValidatedAt) {
		t.Fatalf("the head was %+v (validated at %s) before the runs and %+v (validated at %s) after; want it unchanged",
			before, before.ValidatedAt, after, after.ValidatedAt)
	}
	if _, err := st.Pool.Exec(context.Background(), `
		create table head_read_probe (wrote timestamptz not null);
		create function head_read_probe() returns boolean language plpgsql volatile as $$
		begin
			insert into head_read_probe values (now());
			return true;
		end $$;
		alter table policy_head rename to policy_head_row;
		create view policy_head as select * from policy_head_row where head_read_probe();`); err != nil {
		t.Fatalf("install the write probe on the head read: %v", err)
	}
	code, stdout, stderr := headRun(t, binary, database)
	if code != exitUnknown || stdout != "" || !strings.Contains(stderr, "SQLSTATE 25006") {
		t.Fatalf("policy-head over the write probe = exit %d, stdout %q, stderr %q; want exit %d and the read-only refusal, SQLSTATE 25006", code, stdout, stderr, exitUnknown)
	}
	var wrote int
	if err := st.Pool.QueryRow(context.Background(), `select count(*) from head_read_probe`).Scan(&wrote); err != nil || wrote != 0 {
		t.Fatalf("the probe wrote %d rows (%v) in the head read's transaction, want none", wrote, err)
	}
	if after := readHeadRow(t, st, "policy_head_row"); !after.ValidatedAt.Equal(*before.ValidatedAt) {
		t.Fatalf("validated_at moved from %s to %s", before.ValidatedAt, after.ValidatedAt)
	}
}

func TestPolicyHeadPrintsNoCredential(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	const word = "Zq8vXw3kPj6mRt"
	databaseURL := userinfoURL("postgres", "broker", word, testport.Refused(t)+"/broker?sslmode=disable")
	reference := writeTempFile(t, "identity.json", []byte(`{"configuration_digest":"sha256:cc","descriptor_version":1,"identity_version":1,"profile_file_digest":"sha256:bb","profile_generation":"0","revision":"1","snapshot_digest":"sha256:aa","validated_at":null,"validated_revision":null}`+"\n"))
	for _, args := range [][]string{nil, {againstArg, reference}} {
		code, stdout, stderr := headRun(t, binary, databaseURL, args...)
		if code != exitUnknown || stdout != "" || !strings.Contains(stderr, "connect to Postgres") {
			t.Fatalf("policy-head %v on an unreachable database = exit %d, stdout %q, stderr %q; want exit %d and the connect error", args, code, stdout, stderr, exitUnknown)
		}
		for i := 0; i+4 <= len(word); i++ {
			if part := word[i : i+4]; strings.Contains(stdout+stderr, part) {
				t.Fatalf("policy-head %v printed %q, part of the database password", args, part)
			}
		}
	}
}

func TestPolicyHeadRefusesAnInvalidIdentityFile(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	start := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	database, _ := seedHead(t, 1, fixtureRevision(0, "ada@example.com", start))
	unreachable := "postgres://broker@" + testport.Refused(t) + "/broker?sslmode=disable"
	line := printedHead(t, binary, database)
	base := identityObject(t, line)

	type fault struct{ name, file, says string }
	faults := []fault{
		{"text that is not JSON", "identity_version: 1\n", "is not JSON"},
		{"an array", "[" + line + "]", "is not one JSON object"},
		{"a member named twice", `{"revision":"1",` + line[1:], "names a member more than once"},
		{"an extra member", identityText(t, withMember(base, "message", `"the head moved"`)), "holds message, which is no member of the identity"},
		{"a generation written as a number", identityText(t, withMember(base, "profile_generation", `0`)), "profile_generation is not"},
		{"identity_version 2", identityText(t, withMember(base, "identity_version", `2`)), "identity_version 2 is newer than identity_version 1"},
		{"identity_version as a string", identityText(t, withMember(base, "identity_version", `"1"`)), "identity_version is not"},
		{"descriptor_version as a string", identityText(t, withMember(base, "descriptor_version", `"1"`)), "descriptor_version is not"},
		{"a digest as a number", identityText(t, withMember(base, "snapshot_digest", `5`)), "snapshot_digest is not"},
		{"validated_at that is no time", identityText(t, withMember(base, "validated_at", `"yesterday"`)), "validated_at is not"},
		{"validated_at outside UTC", identityText(t, withMember(base, "validated_at", `"2026-12-07T10:00:00+01:00"`)), "validated_at is not"},
		{"a validation pair half null", identityText(t, withMember(base, "validated_revision", `null`)), "validated_revision and validated_at"},
	}
	for _, member := range identityMemberNames {
		object := maps.Clone(base)
		delete(object, member)
		faults = append(faults, fault{"no " + member, identityText(t, object), "has no " + member})
	}
	for _, member := range []string{"revision", "profile_generation", "validated_revision"} {
		for _, value := range []string{`""`, `"-1"`, `"01"`, `"9223372036854775808"`} {
			faults = append(faults, fault{member + " " + value, identityText(t, withMember(base, member, value)), member + " is not"})
		}
	}
	for _, row := range faults {
		t.Run(row.name, func(t *testing.T) {
			file := writeTempFile(t, "identity.json", []byte(row.file))
			for _, databaseURL := range []string{database, unreachable} {
				code, stdout, stderr := headRun(t, binary, databaseURL, againstArg, file)
				if code != 2 || stdout != "" || !strings.Contains(stderr, file) || !strings.Contains(stderr, row.says) || strings.Contains(stderr, "connect to Postgres") {
					t.Fatalf("policy-head --against a file with %s = exit %d, stdout %q, stderr %q; want exit 2 before any database read, naming %s and %q",
						row.name, code, stdout, stderr, file, row.says)
				}
			}
		})
	}
	for _, row := range []struct {
		name, file string
		exit       int
	}{
		{"generation 0", line, 0},
		{"generation 9223372036854775807", identityText(t, withMember(base, "profile_generation", `"9223372036854775807"`)), 1},
		{"revision 9223372036854775807", identityText(t, withMember(base, "revision", `"9223372036854775807"`)), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, stdout, stderr := headRun(t, binary, database, againstArg, writeTempFile(t, "identity.json", []byte(row.file)))
			if code != row.exit || strings.Count(stdout, "\n") != 1 {
				t.Fatalf("policy-head --against a file with %s = exit %d, stdout %q, stderr %q; want exit %d and a receipt", row.name, code, stdout, stderr, row.exit)
			}
		})
	}
}
