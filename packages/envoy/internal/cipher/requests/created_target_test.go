package requests

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// createdDetail reads request requestID's one request.created audit row's detail, decoded.
func createdDetail(t *testing.T, m *Machine, requestID string) map[string]any {
	t.Helper()
	var raw []byte
	if err := m.Store.Pool.QueryRow(context.Background(), `select detail from audit where kind='request.created' and request_id=$1`, requestID).Scan(&raw); err != nil {
		t.Fatalf("read the request.created audit row of %s: %v", requestID, err)
	}
	var detail map[string]any
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatalf("decode the request.created detail %s: %v", raw, err)
	}
	return detail
}

// TestTheCreatedRowOfARequestNamesItsTargetAndNarrowing: every request.created audit row carries
// target and github_narrowing, an empty target as "" and no narrowing as JSON null, and the
// grant-log line's raw is that same detail. A pending request's detail carries pending_expires_at,
// the deadline its requests row holds; a request decided at creation carries none, since it waits
// for nobody.
//
// The named reverts: leave either member out where its value is empty, as auditDetail leaves out
// every other empty value, and the rows with no target or no narrowing fail; write the pending
// deadline from anything but the row's own, or leave it out, and the pending rows fail.
func TestTheCreatedRowOfARequestNamesItsTargetAndNarrowing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// create makes the request on a machine of its own and answers the machine, the
		// recorder of the lines it logged and the request.
		create func(t *testing.T) (*Machine, *logtest.Recorder, Request)
		state  string
		target string
		// narrowing is the github_narrowing the row must carry: nil for JSON null.
		narrowing map[string]any
	}{
		{
			name: "no target and no narrowing, pending for its person",
			create: func(t *testing.T) (*Machine, *logtest.Recorder, Request) {
				m, enr, key, _ := newFixture(t)
				capture := captureRecords(m)
				req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "ship the release", "DEEL_API_KEY"), "")
				if err != nil {
					t.Fatalf("Create(DEEL_API_KEY): %v", err)
				}
				return m, capture, req
			},
			state: "pending",
		},
		{
			name: "no target and no narrowing, granted at once",
			create: func(t *testing.T) (*Machine, *logtest.Recorder, Request) {
				m, enr, key, _ := newFixture(t)
				capture := captureRecords(m)
				req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read the ledger", "AUTO_TOKEN"), "")
				if err != nil {
					t.Fatalf("Create(AUTO_TOKEN): %v", err)
				}
				return m, capture, req
			},
			state: "granted",
		},
		{
			name: "a target of two repositories and no narrowing, pending for its person",
			create: func(t *testing.T) (*Machine, *logtest.Recorder, Request) {
				m, enr, key := targetFixture(t, policy.TierHuman, "")
				capture := captureRecords(m)
				req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signTargetRequest(t, m, key, "APP_KEY", "https://github.com/acme/widgets", "https://github.com/acme/gadgets"), "")
				if err != nil {
					t.Fatalf("Create(APP_KEY --target acme/widgets acme/gadgets): %v", err)
				}
				return m, capture, req
			},
			state:  "pending",
			target: "acme/gadgets, acme/widgets",
		},
		{
			name: "a target and a narrowing, granted at once",
			create: func(t *testing.T) (*Machine, *logtest.Recorder, Request) {
				m, enr, key := targetFixture(t, policy.TierAgent, "")
				appKeyConverted(t, m, fieldOwnerPermit)
				capture := captureRecords(m)
				req, err := m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, enr), signAsk(t, m, key, new(oneDay), nil, "APP_KEY"), "", GitHubAppNarrowing{Owner: "ada", ReadOnly: true}, "")
				if err != nil {
					t.Fatalf("CreateNarrowed(APP_KEY, ada, read-only): %v", err)
				}
				return m, capture, req
			},
			state:     "granted",
			target:    "ada",
			narrowing: map[string]any{"owner": "ada", "repositories": nil, "read_only": true},
		},
		{
			// On the store before the conversion: BROKER_GITHUB_APP_FIELD_SECRETS names APP_KEY, and its
			// owner, the operator, is served the field by the owner rule.
			name: "a target and a narrowing, granted at once by the settings of an unconverted store",
			create: func(t *testing.T) (*Machine, *logtest.Recorder, Request) {
				m, enr, key := targetFixture(t, policy.TierAgent, "")
				allowField(t, m, policytest.ProfilesFile(policytest.AppProfile("APP_KEY")), "APP_KEY")
				requireUnconverted(t, m)
				capture := captureRecords(m)
				req, err := m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, enr), signAsk(t, m, key, new(oneDay), nil, "APP_KEY"), "", GitHubAppNarrowing{Owner: "ada", ReadOnly: true}, "")
				if err != nil {
					t.Fatalf("CreateNarrowed(APP_KEY, ada, read-only): %v", err)
				}
				return m, capture, req
			},
			state:     "granted",
			target:    "ada",
			narrowing: map[string]any{"owner": "ada", "repositories": nil, "read_only": true},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, capture, req := row.create(t)
			if req.State != row.state {
				t.Fatalf("the request is %s; want %s", req.State, row.state)
			}
			detail := createdDetail(t, m, req.ID)
			target, ok := detail["target"]
			if !ok || target != row.target {
				t.Errorf("the request.created detail %v carries target %#v (present %v); want %q, present", detail, target, ok, row.target)
			}
			narrowing, ok := detail["github_narrowing"]
			if !ok {
				t.Errorf("the request.created detail %v carries no github_narrowing; want it present, null where the request has none", detail)
			} else if want := any(row.narrowing); (row.narrowing == nil && narrowing != nil) || (row.narrowing != nil && !reflect.DeepEqual(narrowing, want)) {
				t.Errorf("the request.created detail carries github_narrowing %#v; want %#v", narrowing, row.narrowing)
			}

			deadline, carried := detail["pending_expires_at"]
			if row.state != "pending" {
				if carried {
					t.Errorf("the request.created detail of a %s request carries pending_expires_at %v; want none", row.state, deadline)
				}
			} else {
				var stored time.Time
				if err := m.Store.Pool.QueryRow(t.Context(), `select pending_expires_at from requests where id=$1`, req.ID).Scan(&stored); err != nil {
					t.Fatalf("read the request's pending_expires_at: %v", err)
				}
				text, _ := deadline.(string)
				written, err := time.Parse(time.RFC3339Nano, text)
				if !carried || err != nil || !written.Equal(stored) {
					t.Errorf("the request.created detail carries pending_expires_at %#v (%v); want the deadline its row holds, %s", deadline, err, stored.UTC().Format(time.RFC3339Nano))
				}
			}

			line := lineFor(t, loggedLines(t, capture, store.GrantLogMessage), "request.created", req.ID)
			var logged map[string]any
			raw, _ := line.attrs["raw"].(string)
			if err := json.Unmarshal([]byte(raw), &logged); err != nil || !reflect.DeepEqual(logged, detail) {
				t.Errorf("the grant-log line's raw is %s (%v); want the audit row's own detail %v", raw, err, detail)
			}
		})
	}
}
