package codegraphbases

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
)

const gateWithdrawalOther = "5b1c3e8a-7d2f-4c6b-9e1a-2f3d4c5b6a71"

func gateWithdrawalIndex(t *testing.T, fixture gateStorageFixture, bucket string, withdrawn []string, generations ...string) Index {
	t.Helper()
	entries := make([]Entry, 0, len(generations))
	for i, generation := range generations {
		entry := fixture.entry(t, bucket, gateRepo, generation, gateHead, int64(i+1))
		entry.Created = entry.Created.Add(time.Duration(i) * time.Second)
		entry.PublishedAt = entry.PublishedAt.Add(time.Duration(i) * time.Second)
		entries = append(entries, entry)
	}
	index := gateTestIndex(entries...)
	index.Withdrawn = append([]string{}, withdrawn...)
	return index
}

func gateWithdrawalFixture(t *testing.T) gateStorageFixture {
	t.Helper()
	fixture := gateStorageFixture{objects: make(map[gateObjectKey][]byte), denied: make(map[gateObjectKey]bool)}
	for _, bucket := range gateBuckets {
		fixture.sources(t, bucket, 1, gateRepo)
	}
	return fixture
}

func gateWithdrawalIndexKey(region string) gateObjectKey {
	return gateObjectKey{gateBuckets[region], gateIndexName(gateRepo), ""}
}

func gateWithdrawalObject(region string) string {
	return "gs://" + gateBuckets[region] + "/" + gateIndexName(gateRepo)
}

func gateWithdrawalReplace(t *testing.T, fixture gateStorageFixture, region, old, replacement string) {
	t.Helper()
	key := gateWithdrawalIndexKey(region)
	if !bytes.Contains(fixture.objects[key], []byte(old)) {
		t.Fatalf("fixture index in %s does not hold %s: %s", region, old, fixture.objects[key])
	}
	fixture.objects[key] = bytes.Replace(fixture.objects[key], []byte(old), []byte(replacement), 1)
}

func gateWithdrawalReady(t *testing.T, fixture gateStorageFixture, wrap func(http.Handler) http.Handler) ([]string, error) {
	t.Helper()
	gateTestRegistration(t)
	store, lagClient := gateTestClients(t, fixture, true, time.Now().Add(-2*time.Hour))
	if wrap != nil {
		server := httptest.NewServer(wrap(http.HandlerFunc(fixture.serve)))
		t.Cleanup(server.Close)
		client, err := storage.NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		store = Store{Client: client}
	}
	image, err := ImageEngine(t.Context(), gateImage, gateImageEnv(t, gateDescriptor))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = Ready(t.Context(), store, gateBuckets, image, lagClient, &out)
	return strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n"), err
}

func gateWithdrawalAllLines(out []string, err error) []string {
	if err == nil {
		return out
	}
	return append(slices.Clone(out), strings.Split(err.Error(), "\n")...)
}

func gateWithdrawalPrefix(region string) string {
	return "repo=" + gateRepo + " bucket=" + gateBuckets[region] + " status="
}

func gateWithdrawalRefuseReady(t *testing.T, lines []string, region, generation string) {
	t.Helper()
	for _, line := range lines {
		if strings.HasPrefix(line, gateWithdrawalPrefix(region)+"ready ") && strings.Contains(line, "generation="+generation+" ") {
			t.Errorf("%s reported generation %s ready although an index withdraws it: %q", region, generation, line)
		}
	}
}

func gateWithdrawalIndexRead(r *http.Request, key gateObjectKey) bool {
	return strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"+key.bucket+"/o/") == key.object && r.URL.Query().Get("alt") == "media"
}

// TestReadyHonoursWithdrawalFromEveryIndex fails if Ready judges a bucket's base
// only by the withdrawals in that bucket's own index, because ready then passes a
// generation that another bucket's index withdraws and that no consumer selects,
// or if the reason for a skipped generation does not name the index that withdrew it.
func TestReadyHonoursWithdrawalFromEveryIndex(t *testing.T) {
	t.Run("central_withdraws_west_newest", func(t *testing.T) {
		fixture := gateWithdrawalFixture(t)
		fixture.index(t, gateBuckets["central"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["central"], []string{gateNewer}, gateGeneration))
		fixture.index(t, gateBuckets["west"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["west"], nil, gateGeneration, gateNewer))
		lines, err := gateWithdrawalReady(t, fixture, nil)
		gateWithdrawalRefuseReady(t, lines, "west", gateNewer)
		if err != nil {
			t.Fatalf("Ready = %v, want west's older usable generation %s to pass\n%s", err, gateGeneration, strings.Join(lines, "\n"))
		}
		checkGateLine(t, lines, gateWithdrawalPrefix("west")+"ready", "generation="+gateGeneration)
		checkGateLine(t, lines, gateWithdrawalPrefix("central")+"ready", "generation="+gateGeneration)
	})
	t.Run("reason_names_withdrawing_index", func(t *testing.T) {
		fixture := gateWithdrawalFixture(t)
		fixture.index(t, gateBuckets["central"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["central"], []string{gateNewer}, gateGeneration))
		fixture.index(t, gateBuckets["west"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["west"], nil, gateNewer))
		lines, err := gateWithdrawalReady(t, fixture, nil)
		gateWithdrawalRefuseReady(t, lines, "west", gateNewer)
		if err == nil {
			t.Errorf("Ready passed although central's index withdraws west's only generation %s\n%s", gateNewer, strings.Join(lines, "\n"))
		}
		checkGateLine(t, lines, gateWithdrawalPrefix("west")+"not-ready", "generation "+gateNewer)
		checkGateLine(t, lines, gateWithdrawalPrefix("west")+"not-ready", gateWithdrawalObject("central"))
	})
	for _, region := range []string{"central", "west"} {
		other := map[string]string{"central": "west", "west": "central"}[region]
		for _, mark := range []string{"entry_withdrawn", "withdrawal_list"} {
			t.Run(region+"/"+mark, func(t *testing.T) {
				fixture := gateWithdrawalFixture(t)
				fixture.index(t, gateBuckets[other], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets[other], nil, gateGeneration))
				index := gateWithdrawalIndex(t, fixture, gateBuckets[region], nil, gateGeneration)
				if mark == "entry_withdrawn" {
					index.Entries[0].Withdrawn = true
				} else {
					index.Withdrawn = []string{gateGeneration}
				}
				fixture.index(t, gateBuckets[region], gateRepo, index)
				lines, err := gateWithdrawalReady(t, fixture, nil)
				if err == nil {
					t.Errorf("Ready passed although %s's index withdraws %s\n%s", region, gateGeneration, strings.Join(lines, "\n"))
				}
				if len(lines) != len(gateBuckets) {
					t.Fatalf("Ready returned %d lines for %d buckets:\n%s", len(lines), len(gateBuckets), strings.Join(lines, "\n"))
				}
				gateWithdrawalRefuseReady(t, lines, other, gateGeneration)
				checkGateLine(t, lines, gateWithdrawalPrefix(region)+"not-ready", "withdrawn")
				checkGateLine(t, lines, gateWithdrawalPrefix(other)+"not-ready", "withdrawn")
				checkGateLine(t, lines, gateWithdrawalPrefix(other)+"not-ready", gateWithdrawalObject(region))
			})
		}
	}
	t.Run("west_withdraws_newer_listed_in_both", func(t *testing.T) {
		fixture := gateWithdrawalFixture(t)
		fixture.index(t, gateBuckets["central"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["central"], nil, gateGeneration, gateNewer))
		fixture.index(t, gateBuckets["west"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["west"], []string{gateNewer}, gateGeneration, gateNewer))
		lines, err := gateWithdrawalReady(t, fixture, nil)
		gateWithdrawalRefuseReady(t, lines, "central", gateNewer)
		if err != nil {
			t.Fatalf("Ready = %v, want both buckets to fall back to %s\n%s", err, gateGeneration, strings.Join(lines, "\n"))
		}
		checkGateLine(t, lines, gateWithdrawalPrefix("west")+"ready", "generation="+gateGeneration)
		checkGateLine(t, lines, gateWithdrawalPrefix("central")+"ready", "generation="+gateGeneration)
	})
}

// TestReadyRefusesPartlyReadIndex fails if Ready passes the gate after it read an
// index only partly (also when a later read of that index is complete), if its result
// lacks the typed line naming that index object (or adds cause text to it), or if it
// drops the withdrawal that parsed in that index, because west then reports ready
// the generation that central withdraws.
func TestReadyRefusesPartlyReadIndex(t *testing.T) {
	typed := "index-partial: " + gateWithdrawalObject("central")
	for _, kind := range []string{"decode_failure", "invalid_retirement", "skipped_entry", "partial_first_read"} {
		t.Run(kind, func(t *testing.T) {
			fixture := gateWithdrawalFixture(t)
			central := gateWithdrawalIndex(t, fixture, gateBuckets["central"], []string{gateNewer}, gateGeneration)
			if kind == "invalid_retirement" {
				central.Retired = []RetiredEntry{{Generation: gateWithdrawalOther, RunSequence: 0, LeftAt: time.Now().UTC()}}
			}
			if kind == "skipped_entry" {
				central = gateWithdrawalIndex(t, fixture, gateBuckets["central"], []string{gateNewer}, gateGeneration, gateWithdrawalOther)
			}
			fixture.index(t, gateBuckets["central"], gateRepo, central)
			var wrap func(http.Handler) http.Handler
			var served atomic.Bool
			switch kind {
			case "decode_failure":
				gateWithdrawalReplace(t, fixture, "central", `"release":"`+gateRelease+`"`, `"release":12`)
			case "skipped_entry":
				gateWithdrawalReplace(t, fixture, "central", `"generation":"`+gateWithdrawalOther+`"`, `"generation":null`)
			case "partial_first_read":
				key := gateWithdrawalIndexKey("central")
				partial := bytes.Replace(fixture.objects[key], []byte(`"release":"`+gateRelease+`"`), []byte(`"release":12`), 1)
				if bytes.Equal(partial, fixture.objects[key]) {
					t.Fatal("the fixture's partial body equals central's index")
				}
				wrap = func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if gateWithdrawalIndexRead(r, key) && served.CompareAndSwap(false, true) {
							w.Header().Set("Content-Type", "application/json")
							w.Header().Set("X-Goog-Generation", "1")
							w.Header().Set("Content-Length", strconv.Itoa(len(partial)))
							_, _ = w.Write(partial)
							return
						}
						next.ServeHTTP(w, r)
					})
				}
			}
			fixture.index(t, gateBuckets["west"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["west"], nil, gateGeneration, gateNewer))
			out, err := gateWithdrawalReady(t, fixture, wrap)
			if kind == "partial_first_read" && !served.Load() {
				t.Fatal("the fixture served no partial read of central's index")
			}
			lines := gateWithdrawalAllLines(out, err)
			if err == nil {
				t.Errorf("Ready passed after a partial read of central's index\n%s", strings.Join(out, "\n"))
			}
			count := 0
			for _, line := range lines {
				if line == typed {
					count++
				} else if strings.Contains(line, "index-partial") {
					t.Errorf("line %q is not exactly the typed reason %q", line, typed)
				}
			}
			if count != 1 {
				t.Errorf("Ready gave %d lines %q, want 1; output and error:\n%s", count, typed, strings.Join(lines, "\n"))
			}
			gateWithdrawalRefuseReady(t, out, "west", gateNewer)
			checkGateLine(t, out, gateWithdrawalPrefix("west")+"ready", "generation="+gateGeneration)
		})
	}
}

// TestReadyRefusesUnreadableIndex fails if Ready passes the gate while it could not
// read an index, including when only its withdrawal read of that index was refused,
// or if no reason names the index object.
func TestReadyRefusesUnreadableIndex(t *testing.T) {
	for _, refusal := range []string{"refused_every_read", "refused_first_read"} {
		t.Run(refusal, func(t *testing.T) {
			fixture := gateWithdrawalFixture(t)
			for _, region := range []string{"central", "west"} {
				fixture.index(t, gateBuckets[region], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets[region], nil, gateGeneration))
			}
			key := gateWithdrawalIndexKey("central")
			var refused atomic.Int32
			wrap := func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if gateWithdrawalIndexRead(r, key) && (refusal == "refused_every_read" || refused.Load() == 0) {
						refused.Add(1)
						w.Header().Set("Content-Type", "application/json")
						http.Error(w, `{"error":{"code":403,"message":"storage permission denied"}}`, http.StatusForbidden)
						return
					}
					next.ServeHTTP(w, r)
				})
			}
			out, err := gateWithdrawalReady(t, fixture, wrap)
			if refused.Load() == 0 {
				t.Fatal("the fixture refused no read of central's index")
			}
			if err == nil {
				t.Errorf("Ready passed although a read of central's index was refused\n%s", strings.Join(out, "\n"))
			}
			if !slices.ContainsFunc(gateWithdrawalAllLines(out, err), func(line string) bool {
				return strings.Contains(line, gateWithdrawalObject("central"))
			}) {
				t.Errorf("no reason names %s; output and error:\n%s", gateWithdrawalObject("central"), strings.Join(gateWithdrawalAllLines(out, err), "\n"))
			}
		})
	}
}

// TestReadyHonoursOnlyParsedWithdrawals fails if Ready withdraws a generation that
// no parsed withdrawal lists (for example every generation another index lists, or
// an element of a withdrawal list that does not parse on its own), or if it reports
// a partial read or refuses the gate after complete reads.
func TestReadyHonoursOnlyParsedWithdrawals(t *testing.T) {
	t.Run("other_generation_withdrawn", func(t *testing.T) {
		fixture := gateWithdrawalFixture(t)
		fixture.index(t, gateBuckets["central"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["central"], []string{gateWithdrawalOther}, gateNewer))
		fixture.index(t, gateBuckets["west"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["west"], nil, gateGeneration, gateNewer))
		out, err := gateWithdrawalReady(t, fixture, nil)
		if err != nil {
			t.Fatalf("Ready = %v, want both buckets ready with %s\n%s", err, gateNewer, strings.Join(out, "\n"))
		}
		checkGateLine(t, out, gateWithdrawalPrefix("west")+"ready", "generation="+gateNewer)
		checkGateLine(t, out, gateWithdrawalPrefix("central")+"ready", "generation="+gateNewer)
		if slices.ContainsFunc(out, func(line string) bool { return strings.Contains(line, "index-partial") }) {
			t.Errorf("Ready reported a partial read after complete reads:\n%s", strings.Join(out, "\n"))
		}
	})
	g := strconv.Quote(gateNewer)
	for _, kind := range []struct{ name, old, replacement string }{
		{"withdrawn_element_not_a_string", `"withdrawn":[]`, `"withdrawn":[12345,{"generation":` + g + `},[` + g + `],null]`},
		{"entry_withdrawn_not_true", `"withdrawn":false`, `"withdrawn":"true"`},
	} {
		t.Run(kind.name, func(t *testing.T) {
			fixture := gateWithdrawalFixture(t)
			central := []string{gateGeneration}
			if kind.name == "entry_withdrawn_not_true" {
				central = []string{gateGeneration, gateNewer}
			}
			fixture.index(t, gateBuckets["central"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["central"], nil, central...))
			key := gateWithdrawalIndexKey("central")
			body := fixture.objects[key]
			at := bytes.LastIndex(body, []byte(kind.old))
			if at < 0 {
				t.Fatalf("fixture index does not hold %s: %s", kind.old, body)
			}
			fixture.objects[key] = fmt.Appendf(nil, "%s%s%s", body[:at], kind.replacement, body[at+len(kind.old):])
			fixture.index(t, gateBuckets["west"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["west"], nil, gateGeneration, gateNewer))
			out, _ := gateWithdrawalReady(t, fixture, nil)
			checkGateLine(t, out, gateWithdrawalPrefix("west")+"ready", "generation="+gateNewer)
		})
	}
}
