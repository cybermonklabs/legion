package cipherclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func storeFor(t *testing.T) SignInStore {
	t.Helper()
	return SignInStore{Dir: filepath.Join(t.TempDir(), "signins")}
}

func signedIn(t *testing.T, person string) SignInRecord {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("make a box key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("write the box key: %v", err)
	}
	return SignInRecord{
		Person: person, Issuer: "https://accounts.example", ClientID: "example-device-client",
		RefreshToken: "re" + "fresh-token-of-" + person,
		BoxKey:       string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		Thumbprint:   "thumbprint-of-" + person, SignedInAt: time.Now().UTC(),
	}
}

func TestASecondPersonSignsInBesideTheFirst(t *testing.T) {
	t.Parallel()
	store := storeFor(t)
	ada, grace := signedIn(t, "ada@example.com"), signedIn(t, "grace@example.com")
	for _, record := range []SignInRecord{ada, grace} {
		if err := store.Write(record); err != nil {
			t.Fatalf("Write %s: %v", record.Person, err)
		}
	}
	records, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(records) != 2 || records[0].Person != "ada@example.com" || records[1].Person != "grace@example.com" {
		t.Fatalf("List = %v, want both people, by person", records)
	}
	if records[0].RefreshToken == records[1].RefreshToken || records[0].BoxKey == records[1].BoxKey {
		t.Error("the two sign-ins share a refresh token or a box key; each person's is their own")
	}

	again := signedIn(t, "ada@example.com")
	again.EnrollmentID = "enrollment-2"
	if err := store.Write(again); err != nil {
		t.Fatalf("Write again: %v", err)
	}
	records, err = store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("List = %d records, want 2: a second sign-in as one person adds no record", len(records))
	}
	if records[0].EnrollmentID != "enrollment-2" || records[1].RefreshToken != grace.RefreshToken {
		t.Errorf("the second sign-in left %v, want ada's replaced and grace's untouched", records)
	}
}

func TestOneSignInIsUsedWithoutBeingNamed(t *testing.T) {
	t.Parallel()
	store := storeFor(t)
	if err := store.Write(signedIn(t, "ada@example.com")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	chosen, err := store.Choose("")
	if err != nil {
		t.Fatalf("Choose with nothing named: %v", err)
	}
	if chosen.Person != "ada@example.com" {
		t.Errorf("Choose = %s, want the one person signed in here", chosen.Person)
	}
	if _, err := chosen.Key(); err != nil {
		t.Errorf("the chosen record's box key: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestMoreThanOneSignInIsRefusedUntilToldWhich(t *testing.T) {
	t.Parallel()
	store := storeFor(t)
	for _, person := range []string{"ada@example.com", "grace@example.com"} {
		if err := store.Write(signedIn(t, person)); err != nil {
			t.Fatalf("Write %s: %v", person, err)
		}
	}
	_, err := store.Choose("")
	if err == nil {
		t.Fatal("Choose with two people signed in and nothing named answered a sign-in")
	}
	for _, want := range []string{"ada@example.com", "grace@example.com", PersonVar} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal is %q, want it to carry %q", err, want)
		}
	}
	chosen, err := store.Choose("GRACE@example.com")
	if err != nil {
		t.Fatalf("Choose grace: %v", err)
	}
	if chosen.Person != "grace@example.com" {
		t.Errorf("Choose = %s, want grace, whom the variable named whatever its case", chosen.Person)
	}
	_, err = store.Choose("mallory@example.com")
	if err == nil || !strings.Contains(err.Error(), SignInCommand) {
		t.Fatalf("Choose of someone not signed in here = %v, want a refusal naming %s", err, SignInCommand)
	}
}

func TestTwoFilesForOnePersonDoNotChooseASigner(t *testing.T) {
	t.Parallel()
	const person = "ada@example.com"
	store := storeFor(t)
	if err := store.Write(signedIn(t, person)); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(store.Path(person))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "duplicate.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, selector := range []string{"", "ADA@example.com"} {
		if _, err := store.Choose(selector); err == nil {
			t.Fatal("the store chose a sign-in despite a second file for the same person")
		}
	}
}

func TestTwoCanonicalFilesThatMatchOneSelectorDoNotChooseASigner(t *testing.T) {
	t.Parallel()
	store := storeFor(t)
	for _, person := range []string{"s@example.com", "ſ@example.com"} {
		if err := store.Write(signedIn(t, person)); err != nil {
			t.Fatal(err)
		}
	}
	if records, err := store.List(); err != nil || len(records) != 2 {
		t.Fatalf("list the two canonical files: found %d, error %v", len(records), err)
	}
	_, err := store.Choose("s@example.com")
	_, nobody := store.Choose("nobody@example.com")
	if nobody == nil || !strings.Contains(nobody.Error(), PersonVar) {
		t.Fatalf("control: choose a selector that matches no record: %v; want a refusal naming %s", nobody, PersonVar)
	}
	if err == nil || errors.Is(err, ErrNoSignIn) || err.Error() == nobody.Error() || strings.Contains(err.Error(), PersonVar) ||
		!strings.Contains(err.Error(), SignInDirVar) || strings.Contains(err.Error(), store.Dir) || strings.ContainsAny(err.Error(), "\r\n") {
		t.Fatalf("choose a selector that matches both records: %v; want a one-line refusal of its own that names %s and not the directory", err, SignInDirVar)
	}
}

func TestRenewalsThatStartedWithTheSameLoginCanBothComplete(t *testing.T) {
	t.Parallel()
	store := storeFor(t)
	record := signedIn(t, "ada@example.com")
	record.EnrollmentID = "lapsed"
	if err := store.Write(record); err != nil {
		t.Fatal(err)
	}
	prior, err := store.Choose(record.Person)
	if err != nil {
		t.Fatal(err)
	}
	for _, enrollment := range []string{"first-renewal", "second-renewal"} {
		renewed, err := store.UpdateEnrollment(prior, enrollment)
		if err != nil || renewed.EnrollmentID != enrollment || renewed.BoxKey != record.BoxKey {
			t.Fatalf("%s did not renew the same login: %v", enrollment, err)
		}
	}
	current, err := store.Choose(record.Person)
	if err != nil || current.EnrollmentID != "second-renewal" || current.BoxKey != record.BoxKey {
		t.Fatalf("the store did not retain the second renewal of the same login: %v", err)
	}
}

func TestBoundEnrollmentUpdateKeepsTheRevisionThatWon(t *testing.T) {
	t.Parallel()
	store := storeFor(t)
	record := signedIn(t, "ada@example.com")
	record.EnrollmentID = "initial"
	if err := store.Write(record); err != nil {
		t.Fatal(err)
	}
	prior, err := store.Choose(record.Person)
	if err != nil {
		t.Fatal(err)
	}
	winner, err := store.UpdateBoundEnrollment(prior, "winner")
	if err != nil || winner.EnrollmentID != "winner" || winner.Binding().Lineage != prior.Binding().Lineage {
		t.Fatalf("the selected record did not accept its own enrollment update: %v", err)
	}
	if _, err := store.UpdateBoundEnrollment(prior, "stale"); !errors.Is(err, errSignInChanged) {
		t.Fatalf("the now-stale binding got %v, want a sign-in change refusal", err)
	}
	kept, err := store.Choose(record.Person)
	if err != nil || kept.Binding() != winner.Binding() {
		t.Fatal("the stale update changed the winning revision")
	}
}

func TestSignInRenewalStaysInTheDirectoryItLocked(t *testing.T) {
	// Not parallel: it observes the blocked renewal in the process's goroutine stacks.
	record := signedIn(t, "ada@example.com")
	record.EnrollmentID = "initial"
	a, b, alias := signInStoresWithAlias(t, record)
	prior, err := alias.Choose(record.Person)
	if err != nil {
		t.Fatal(err)
	}
	lockA := holdSignInWriteLock(t, a)
	holdSignInWriteLock(t, b)

	done := make(chan error, 1)
	go func() {
		renewed, err := alias.UpdateEnrollment(prior, "renewed")
		if err == nil && renewed.EnrollmentID != "renewed" {
			err = errors.New("renewal did not return the newly written enrollment")
		}
		done <- err
	}()

	stack := make([]byte, 64<<10)
	testwait.UntilBeforeAnswer(t, "the renewal is waiting in the writer lock", "renewal", done, func() (string, bool) {
		n := runtime.Stack(stack, true)
		for n == len(stack) {
			stack = make([]byte, 2*len(stack))
			n = runtime.Stack(stack, true)
		}
		for _, trace := range strings.Split(string(stack[:n]), "\n\n") {
			header, _, _ := strings.Cut(trace, "\n")
			if strings.Contains(header, "[syscall") && strings.Contains(trace, "cipherclient.lockSignInFile(") &&
				strings.Contains(trace, "cipherclient.SignInStore.updateEnrollment(") {
				return "waiting in the writer lock", true
			}
		}
		return "still waiting to observe the writer", false
	})
	repointSignInStoreAlias(t, alias, b)
	if err := lockA.Close(); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the renewal finishes while B is locked", done); err != nil {
		t.Fatal(err)
	}

	inB, err := b.Choose(record.Person)
	if err != nil {
		t.Fatal(err)
	}
	if inB.EnrollmentID != "initial" {
		t.Error("renewal changed B while holding A's lock and B's lock was still held")
	}
	inA, err := a.Choose(record.Person)
	if err != nil {
		t.Fatal(err)
	}
	if inA.EnrollmentID != "renewed" {
		t.Error("renewal did not update A after acquiring A's lock")
	}
	if inA.Binding().Lineage != prior.Binding().Lineage {
		t.Error("accessing A directly after renewing through its alias changed the login lineage")
	}
}

func TestSignInRenewalRejectsTheSameRecordInAReplacementDirectory(t *testing.T) {
	t.Parallel()
	record := signedIn(t, "ada@example.com")
	record.EnrollmentID = "initial"
	a, b, alias := signInStoresWithAlias(t, record)
	prior, err := alias.Choose(record.Person)
	if err != nil {
		t.Fatal(err)
	}
	repointSignInStoreAlias(t, alias, b)
	if _, err := alias.UpdateEnrollment(prior, "renewed"); !errors.Is(err, errSignInChanged) {
		t.Errorf("renewal into a replacement directory returned %v, want a stale sign-in refusal", err)
	}
	for _, store := range []SignInStore{a, b} {
		current, err := store.Choose(record.Person)
		if err != nil {
			t.Fatal(err)
		}
		if current.EnrollmentID != "initial" {
			t.Error("a failed renewal changed the enrollment")
		}
	}
}

func signInStoresWithAlias(t *testing.T, record SignInRecord) (a, b, alias SignInStore) {
	t.Helper()
	dir := t.TempDir()
	a, b = SignInStore{Dir: filepath.Join(dir, "a")}, SignInStore{Dir: filepath.Join(dir, "b")}
	alias = SignInStore{Dir: filepath.Join(dir, "alias")}
	for _, store := range []SignInStore{a, b} {
		if err := store.Write(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(a.Dir, alias.Dir); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("cannot create a directory symlink: %v", err)
		}
		t.Fatal(err)
	}
	return a, b, alias
}

func holdSignInWriteLock(t *testing.T, store SignInStore) *os.File {
	t.Helper()
	lock, err := os.OpenFile(filepath.Join(store.Dir, ".record-write-lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	if err := lockSignInFile(lock); err != nil {
		t.Fatal(err)
	}
	return lock
}

func repointSignInStoreAlias(t *testing.T, alias, target SignInStore) {
	t.Helper()
	if err := os.Remove(alias.Dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target.Dir, alias.Dir); err != nil {
		t.Fatal(err)
	}
}

func TestABoundRenewalKeepsTheFileTheStoreSelected(t *testing.T) {
	t.Parallel()
	store := storeFor(t)
	record := signedIn(t, "ada@example.com")
	record.EnrollmentID = "original-enrollment"
	if err := store.Write(record); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(store.Dir, "saved-sign-in.json")
	if err := os.Rename(store.Path(record.Person), original); err != nil {
		t.Fatal(err)
	}
	prior, err := store.Choose(record.Person)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateBoundEnrollment(prior, "renewed-enrollment"); err != nil {
		t.Fatal(err)
	}
	after, err := store.Read(original)
	if err != nil || after.EnrollmentID != "renewed-enrollment" || after.Binding().Lineage != prior.Binding().Lineage {
		t.Fatalf("the selected file did not retain its renewed enrollment and lineage: %v", err)
	}
	if _, err := os.Stat(store.Path(record.Person)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("renewal created another record for this login: stat error %v", err)
	}
}

func TestANewLoginSupersedesARenamedSignIn(t *testing.T) {
	t.Parallel()
	store := storeFor(t)
	original := signedIn(t, "ada@example.com")
	original.EnrollmentID = "first-enrollment"
	if err := store.Write(original); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(store.Path(original.Person), filepath.Join(store.Dir, "saved-sign-in.json")); err != nil {
		t.Fatal(err)
	}
	prior, err := store.Choose(original.Person)
	if err != nil {
		t.Fatal(err)
	}
	replacement := signedIn(t, original.Person)
	replacement.EnrollmentID = "new-enrollment"
	if err := store.Write(replacement); err != nil {
		t.Fatal(err)
	}
	active, err := store.Choose(original.Person)
	if err != nil || active.EnrollmentID != replacement.EnrollmentID || active.BoxKey != replacement.BoxKey {
		t.Fatalf("the new login is not the selected record: %v", err)
	}
	if _, err := store.UpdateEnrollment(prior, "late-enrollment"); !errors.Is(err, errSignInChanged) {
		t.Fatalf("the replaced login's renewal was not refused: %v", err)
	}
}

func TestANewLoginSupersedesDuplicateLegacySignIns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		canonical bool
	}{
		{name: "standard and renamed", canonical: true},
		{name: "both renamed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := storeFor(t)
			other := signedIn(t, "grace@example.com")
			if err := store.Write(other); err != nil {
				t.Fatal(err)
			}
			older := signedIn(t, "ada@example.com")
			if err := store.Write(older); err != nil {
				t.Fatal(err)
			}
			original := store.Path(older.Person)
			if !tc.canonical {
				renamed := filepath.Join(store.Dir, "first-login.json")
				if err := os.Rename(original, renamed); err != nil {
					t.Fatal(err)
				}
				original = renamed
			}
			older, err := store.Read(original)
			if err != nil {
				t.Fatal(err)
			}
			stale := signedIn(t, older.Person)
			raw, err := json.Marshal(stale)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(store.Dir, "second-login.json")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			stale, err = store.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Choose(older.Person); err == nil {
				t.Fatal("the duplicate fixture was not ambiguous")
			}
			replacement := signedIn(t, older.Person)
			replacement.EnrollmentID = "replacement-enrollment"
			if err := store.Write(replacement); err != nil {
				t.Fatalf("the new login could not replace both prior records: %v", err)
			}
			active, err := store.Choose(older.Person)
			if err != nil || active.EnrollmentID != replacement.EnrollmentID || active.BoxKey != replacement.BoxKey {
				t.Fatalf("the new login is not the selected record: %v", err)
			}
			for _, prior := range []SignInRecord{older, stale} {
				if _, err := store.UpdateEnrollment(prior, "late-enrollment"); !errors.Is(err, errSignInChanged) {
					t.Fatalf("a superseded login could still update the active record: %v", err)
				}
			}
			unrelated, err := store.Choose(other.Person)
			if err != nil || unrelated.BoxKey != other.BoxKey {
				t.Fatalf("the other person's selected sign-in changed: %v", err)
			}
		})
	}
}

func TestRenewalPreservesOtherFieldsOfAnExistingSignIn(t *testing.T) {
	t.Parallel()
	store := storeFor(t)
	record := signedIn(t, "ada@example.com")
	if err := store.Write(record); err != nil {
		t.Fatal(err)
	}
	path := store.Path(record.Person)
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fields := make(map[string]json.RawMessage)
	if err := json.Unmarshal(saved, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "signed_in_at")
	fields["fixture_from_another_writer"] = json.RawMessage("true")
	saved, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	prior, err := store.Choose(record.Person)
	if err != nil {
		t.Fatal(err)
	}
	active, err := store.UpdateBoundEnrollment(prior, "updated-enrollment")
	if err != nil {
		t.Fatal(err)
	}
	if active.Binding().Lineage != prior.Binding().Lineage || active.EnrollmentID != "updated-enrollment" {
		t.Fatal("updating the enrollment changed which login holds the file")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var updated map[string]json.RawMessage
	if err := json.Unmarshal(after, &updated); err != nil {
		t.Fatal(err)
	}
	if _, present := updated["signed_in_at"]; present || string(updated["fixture_from_another_writer"]) != string(fields["fixture_from_another_writer"]) {
		t.Fatal("renewal rewrote fields other than the enrollment")
	}
}

// If this test fails because it is brittle, delete it.
func TestNobodySignedInNamesTheCommandThatSignsOneIn(t *testing.T) {
	t.Parallel()
	store := storeFor(t)
	records, err := store.List()
	if err != nil || records != nil {
		t.Fatalf("List of a machine with no sign-ins = %v, %v; want none and no error", records, err)
	}
	if _, err := store.Choose(""); err == nil || !strings.Contains(err.Error(), SignInCommand) {
		t.Fatalf("Choose on a machine with no sign-ins = %v, want a refusal naming %s", err, SignInCommand)
	}
}

func TestASignInIsReadableByItsOwnUserAlone(t *testing.T) {
	t.Parallel()
	store := storeFor(t)
	record := signedIn(t, "ada@example.com")
	if err := store.Write(record); err != nil {
		t.Fatalf("Write: %v", err)
	}
	directory, err := os.Stat(store.Dir)
	if err != nil {
		t.Fatalf("stat the sign-in directory: %v", err)
	}
	if mode := directory.Mode().Perm(); mode != 0o700 {
		t.Errorf("the sign-in directory is %o, want 700", mode)
	}
	file, err := os.Stat(store.Path(record.Person))
	if err != nil {
		t.Fatalf("stat the record: %v", err)
	}
	if mode := file.Mode().Perm(); mode != 0o600 {
		t.Errorf("%s's record is %o, want 600: it holds a box key and a Google refresh token", record.Person, mode)
	}
}
