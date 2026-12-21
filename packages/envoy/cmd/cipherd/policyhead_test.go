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

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testport"
)

// identityMemberNames are the nine members of the identity policy-head prints, sorted.
var identityMemberNames = []string{"configuration_digest", "descriptor_version", "identity_version", "profile_file_digest",
	"profile_generation", "revision", "snapshot_digest", "validated_at", "validated_revision"}

// againstArg is policy-head's --against as a command line writes it.
const againstArg = "--" + policyHeadAgainstFlag

// headPublicURL is the BROKER_PUBLIC_URL headRun gives policy-head: the address
// configurationBrokerEnv gives a broker it boots, whose head a seeded store commits to as well
// (openHeadStore).
const headPublicURL = "http://127.0.0.1:0"

// headRun is headRunAt for the broker at headPublicURL.
func headRun(t *testing.T, bin, databaseURL string, args ...string) (int, string, string) {
	t.Helper()
	return headRunAt(t, bin, databaseURL, headPublicURL, args...)
}

// headRunAt runs the built broker's `policy-head` with args and BROKER_DATABASE_URL and
// BROKER_PUBLIC_URL as its whole environment, the two settings the subcommand reads; an empty
// databaseURL or publicURL leaves that setting unset.
func headRunAt(t *testing.T, bin, databaseURL, publicURL string, args ...string) (int, string, string) {
	t.Helper()
	var env []string
	if databaseURL != "" {
		env = append(env, "BROKER_DATABASE_URL="+databaseURL)
	}
	if publicURL != "" {
		env = append(env, "BROKER_PUBLIC_URL="+publicURL)
	}
	return runBinary(t, bin, env, append([]string{policyHeadCommand}, args...)...)
}

// printedHead is what the built broker's `policy-head` prints for the database at databaseURL,
// which must be exit 0, one line and nothing on stderr.
func printedHead(t *testing.T, bin, databaseURL string) string {
	t.Helper()
	code, stdout, stderr := headRun(t, bin, databaseURL)
	if code != 0 || stderr != "" || strings.Count(stdout, "\n") != 1 || !strings.HasSuffix(stdout, "\n") {
		t.Fatalf("broker policy-head = exit %d, stdout %q, stderr %q; want exit 0 and one line", code, stdout, stderr)
	}
	return stdout
}

// fixtureRevision is a complete full load's observation of a fixture policy at generation: one
// served name, owned by owner, with the digests of fixture bytes, started at started.
func fixtureRevision(generation int64, owner string, started time.Time) policyrev.Candidate {
	snapshot := fmt.Sprintf(`{"audited":{"FIXTURE_KEY":{"owner":%q,"tier":"agent","requesters":"","max-grant":"0s","judge":0}}}`, owner)
	digest := func(text string) string {
		sum := sha256.Sum256([]byte(text))
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	return policyrev.Candidate{SnapshotDigest: digest(snapshot), ProfileGeneration: generation, ProfileFileDigest: digest("fixture profiles file"),
		ConfigurationDigest: digest("fixture configuration"), DescriptorVersion: 1, Snapshot: json.RawMessage(snapshot), Full: true, Started: started}
}

// seedHead is a database of t's own (storetest.URL) whose policy revisions are numbered from
// first, as a database that committed first-1 revisions before them would number them, with each
// of candidates committed on the head before it, and the one store open on it, closed when t
// ends.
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

// commitRevisions commits each of candidates to st in turn, each on the head the one before it
// left (store.CommitPolicyRevision).
func commitRevisions(t *testing.T, st *store.Store, candidates ...policyrev.Candidate) {
	t.Helper()
	head, err := st.PolicyHead(context.Background())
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

// openHeadStore opens the database at databaseURL as the broker at headPublicURL opens it, keyed
// by that broker's head (policyBroker), closed when t ends.
func openHeadStore(t *testing.T, databaseURL string) *store.Store {
	t.Helper()
	return openHeadStoreAt(t, databaseURL, headPublicURL)
}

// openHeadStoreAt opens the database at databaseURL as the broker at publicURL opens it, keyed by
// that broker's head (policyBroker), closed when t ends.
func openHeadStoreAt(t *testing.T, databaseURL, publicURL string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.PolicyBroker = policyBroker(config.Config{PublicURL: publicURL})
	return st
}

// headRow is the head row and its revision's row as the database holds them, each bigint as
// PostgreSQL writes it.
type headRow struct {
	Revision, SnapshotDigest, ProfileGeneration, ProfileFileDigest, ConfigurationDigest string
	DescriptorVersion                                                                   int
	ValidatedRevision                                                                   *string
	ValidatedAt                                                                         *time.Time
}

// readHeadRow reads st's broker's head from table, policy_heads or the table a probe moved it to,
// and its revision, from st by SQL of the test's own rather than the subcommand's reader.
func readHeadRow(t *testing.T, st *store.Store, table string) headRow {
	t.Helper()
	var row headRow
	err := st.Pool.QueryRow(context.Background(), `select h.revision::text, r.snapshot_digest,
		r.profile_generation::text, r.profile_file_digest, r.configuration_digest, r.descriptor_version,
		h.validated_revision::text, h.validated_at from `+table+` h join policy_revisions r on r.revision = h.revision
		where h.broker = $1`, st.PolicyBroker).Scan(
		&row.Revision, &row.SnapshotDigest, &row.ProfileGeneration, &row.ProfileFileDigest, &row.ConfigurationDigest,
		&row.DescriptorVersion, &row.ValidatedRevision, &row.ValidatedAt)
	if err != nil {
		t.Fatalf("read the head row: %v", err)
	}
	return row
}

// identityObject reads one printed identity as its members, each its JSON text.
func identityObject(t *testing.T, line string) map[string]json.RawMessage {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &object); err != nil {
		t.Fatalf("the identity %q: %v", line, err)
	}
	return object
}

// identityText is object as an identity file holds it: one compact line, members in key order,
// and a final newline.
func identityText(t *testing.T, object map[string]json.RawMessage) string {
	t.Helper()
	data, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

// withMember is a copy of object with member's JSON text set to value.
func withMember(object map[string]json.RawMessage, member, value string) map[string]json.RawMessage {
	changed := maps.Clone(object)
	changed[member] = json.RawMessage(value)
	return changed
}

// wantReceipt is the one RFC 8785 line --against prints, written out here member by member rather
// than by the serializer under test: comparison, differs, head (the database's identity line),
// reference (the file's text, every byte of it, as a JSON string) and result, in key order.
func wantReceipt(reference, head string, differs []string) string {
	result, names := "equal", "[]"
	if len(differs) > 0 {
		result, names = "differs", `["`+strings.Join(differs, `","`)+`"]`
	}
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(reference)
	return `{"comparison":"full","differs":` + names + `,"head":` + strings.TrimSuffix(head, "\n") + `,"reference":"` + quoted + `","result":"` + result + `"}` + "\n"
}

// sameContent reports whether two identities name one revision with one content: the revision
// and the five content members `policy-head --against` compares. The validation pair is local
// to when each was read.
func sameContent(a, b policy.HeadIdentity) bool {
	return a.IdentityVersion == b.IdentityVersion && a.Revision == b.Revision && a.SnapshotDigest == b.SnapshotDigest &&
		a.ProfileGeneration == b.ProfileGeneration && a.ProfileFileDigest == b.ProfileFileDigest &&
		a.ConfigurationDigest == b.ConfigurationDigest && a.DescriptorVersion == b.DescriptorVersion
}

// TestPolicyHeadPrintsTheCommittedIdentity: after a broker's boot committed a revision and its
// full validation, the built broker's policy-head prints one RFC 8785 line whose members are
// exactly the nine of the identity, equal to the head row, with its revision and content members
// those of the identity field of the boot's `broker: policy revision` line, and no store prefix or
// file path. On a database seeded at the bigint maximum the generation prints as that exact
// base-10 string, and once a partial reread moves the head past the validated revision, both
// validation members print null.
//
// Controls: add a member outside the allowlist, and the members row fails; write the generation
// as a JSON number, and the maximum prints 9223372036854776000.
func TestPolicyHeadPrintsTheCommittedIdentity(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	t.Run("after a broker's boot and its full validation", func(t *testing.T) {
		database := storetest.URL(t)
		memory := emptyMemoryFile(t)
		broker := startBroker(t, brokerOptions{Binary: binary, Env: configurationBrokerEnv(t, database, withSettings(map[string]string{"BROKER_MEMORY_SECRETS_FILE": memory}))})
		adopted := adoptedIdentity(t, broker)
		// The head this run prints is the boot's: a broker that went on running could stamp a later
		// full load's observation between the row read and the print.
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

		row := readHeadRow(t, openHeadStore(t, database), "policy_heads")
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

// TestPolicyHeadRefusesADatabaseWithNoHead: an empty database, migrated with no revision
// committed, exits 3 saying that no head exists, with --against too, and so does a database whose
// one head is another broker's, which policy-head names by its address; an unreachable database
// exits 3; none prints an identity or a receipt. A BROKER_DATABASE_URL or a BROKER_PUBLIC_URL
// that config.LoadPolicyHead refuses (none, the removed password placeholder, an RDS IAM URL that
// verifies no host; no address, an address with a path) and an argument beside the flags exit 2,
// before any connection.
//
// Control: print a zero identity and exit 0 for a database with no head, and the empty rows fail.
func TestPolicyHeadRefusesADatabaseWithNoHead(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	empty := storetest.URL(t)
	othersHead, _ := seedHead(t, 1, fixtureRevision(0, "ada@example.com", time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)))
	unreachable := "postgres://broker@" + testport.Refused(t) + "/broker?sslmode=disable"
	reference := writeTempFile(t, "identity.json", []byte(`{"configuration_digest":"sha256:cc","descriptor_version":1,"identity_version":1,"profile_file_digest":"sha256:bb","profile_generation":"0","revision":"1","snapshot_digest":"sha256:aa","validated_at":null,"validated_revision":null}`+"\n"))
	for _, row := range []struct {
		name, databaseURL, publicURL string
		args                         []string
		exit                         int
		says                         string
	}{
		{"an empty database", empty, headPublicURL, nil, exitUnknown, "no policy head"},
		{"an empty database against a file", empty, headPublicURL, []string{againstArg, reference}, exitUnknown, "no policy head"},
		{"another broker's head alone", othersHead, "http://localhost:0", nil, exitUnknown, "no policy head of the broker at BROKER_PUBLIC_URL http://localhost:0"},
		{"an unreachable database", unreachable, headPublicURL, nil, exitUnknown, "connect to Postgres"},
		{"an unreachable database against a file", unreachable, headPublicURL, []string{againstArg, reference}, exitUnknown, "connect to Postgres"},
		{"no BROKER_DATABASE_URL", "", headPublicURL, nil, 2, "BROKER_DATABASE_URL is required"},
		{"the removed password placeholder", "postgres://broker:${BROKER_DATABASE_PASSWORD}@" + testport.Refused(t) + "/broker", headPublicURL, nil, 2, "names the removed ${BROKER_DATABASE_PASSWORD} placeholder"},
		{"an RDS IAM URL that verifies no host", "postgres://agent_secrets_broker@" + rdsTestHost + ":5432/agent_secrets?sslmode=require", headPublicURL, nil, 2, "BROKER_DATABASE_URL signs in to " + rdsTestHost + " by RDS IAM token"},
		{"no BROKER_PUBLIC_URL", empty, "", nil, 2, "BROKER_PUBLIC_URL is required"},
		{"a BROKER_PUBLIC_URL with a path", empty, "https://broker.example/head", nil, 2, "BROKER_PUBLIC_URL must be an absolute URL with no path"},
		{"an argument", empty, headPublicURL, []string{"extra"}, 2, "usage: broker policy-head"},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, stdout, stderr := headRunAt(t, binary, row.databaseURL, row.publicURL, row.args...)
			if code != row.exit || stdout != "" || !strings.Contains(stderr, row.says) {
				t.Fatalf("policy-head %v = exit %d, stdout %q, stderr %q; want exit %d, nothing on stdout and %q", row.args, code, stdout, stderr, row.exit, row.says)
			}
		})
	}
}

// TestPolicyHeadPrintsTheHeadOfTheBrokerItNames: on a database where two brokers of two addresses
// each committed a head of their own, at generations 4 and 5, policy-head prints the head of the
// broker whose BROKER_PUBLIC_URL it is given, and each one's revision is its own.
//
// Control: read the head of one key whatever the address, and the second broker's row prints
// generation 4.
func TestPolicyHeadPrintsTheHeadOfTheBrokerItNames(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	start := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	database, _ := seedHead(t, 1, fixtureRevision(4, "ada@example.com", start))
	const other = "http://localhost:0"
	commitRevisions(t, openHeadStoreAt(t, database, other), fixtureRevision(5, "ada@example.com", start))
	for _, row := range []struct {
		publicURL, generation, revision string
	}{{headPublicURL, `"4"`, `"1"`}, {other, `"5"`, `"2"`}} {
		code, stdout, stderr := headRunAt(t, binary, database, row.publicURL)
		if code != 0 || stderr != "" {
			t.Fatalf("policy-head at %s = exit %d, stderr %q; want exit 0", row.publicURL, code, stderr)
		}
		members := identityObject(t, stdout)
		if string(members["profile_generation"]) != row.generation || string(members["revision"]) != row.revision {
			t.Errorf("policy-head at %s printed generation %s at revision %s; want that broker's head, generation %s at revision %s",
				row.publicURL, members["profile_generation"], members["revision"], row.generation, row.revision)
		}
	}
}

// TestPolicyHeadComparesContentNotTheRevisionNumber: --against compares the content members
// alone. A database seeded with the same snapshot under revision 41, validated an hour later,
// passes against the identity another database printed at revision 1; a database whose generation
// is 9007199254740993 differs from one at 9007199254740992; a file whose snapshot digest, profile
// generation, file digest, configuration digest or descriptor version differs exits 1 naming that
// member, and one whose revision and validation pair alone differ passes. Each of those prints
// the one receipt line, comparison, differs sorted, head, reference (the file's every byte, its
// final newline and an indented file's whitespace included) and result, in key order. --compare
// is no flag of it.
//
// Controls: compare the revision, and the seeded-copy row fails; print the receipt in declared
// order, or with reference re-serialized, and the receipt rows fail; write the generation as a
// JSON number, and the bigint pair compares equal.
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

// TestPolicyHeadWritesNothing: a run with and without --against leaves the head and its validation
// pair as they were, and reads them in a read-only transaction: once the database's policy_heads
// is a view whose rows write to a probe table, the run's read fails with PostgreSQL's
// read_only_sql_transaction (SQLSTATE 25006), exits 3 with no receipt, and the probe table stays
// empty.
//
// Controls: let the run refresh validated_at, and the unchanged row sees the new time; drop
// pgx.ReadOnly from the head read, and the probe's write succeeds.
func TestPolicyHeadWritesNothing(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	start := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	database, st := seedHead(t, 1, fixtureRevision(3, "ada@example.com", start))
	before := readHeadRow(t, st, "policy_heads")
	reference := writeTempFile(t, "identity.json", []byte(printedHead(t, binary, database)))
	if code, _, stderr := headRun(t, binary, database, againstArg, reference); code != 0 {
		t.Fatalf("policy-head --against its own head = exit %d, stderr %q; want 0", code, stderr)
	}
	if after := readHeadRow(t, st, "policy_heads"); after.Revision != before.Revision || *after.ValidatedRevision != *before.ValidatedRevision ||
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
		alter table policy_heads rename to policy_heads_row;
		create view policy_heads as select * from policy_heads_row where head_read_probe();`); err != nil {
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
	if after := readHeadRow(t, st, "policy_heads_row"); !after.ValidatedAt.Equal(*before.ValidatedAt) {
		t.Fatalf("validated_at moved from %s to %s", before.ValidatedAt, after.ValidatedAt)
	}
}

// TestPolicyHeadPrintsNoCredential: with BROKER_DATABASE_URL holding a password for a host that
// refuses every connection, the run exits 3 and nothing it prints, with or without --against,
// holds any four characters of the password.
//
// Control: print the raw URL in the error, and the row fails.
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

// TestPolicyHeadRefusesAnInvalidIdentityFile: an --against file that is not the identity
// policy-head prints exits 2 naming the fault and reads no database: the same refusal on a
// database whose head the file's content matches and on one that refuses every connection. The
// faults are text that is not JSON, a value that is no object, a member named twice, each of the
// nine members missing, an extra member, a generation written as a number, an identity_version of
// 2, a version or digest of another type, a bigint member that is "", "-1", "01" or
// 9223372036854775808, a validated_at that is no RFC 3339 UTC time and a validation pair half
// null. 0 and 9223372036854775807 are bigints it reads.
//
// Control: ignore unknown members, and the extra-member run exits 0.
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
