package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
)

func TestSelfListsNoGrantOnceItsLeaseLapsedAfterTheProof(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		change        string
		wantListed    bool
		wantLeaseLive bool
		wantRevoked   bool
	}{
		{
			name:          "live",
			wantListed:    true,
			wantLeaseLive: true,
		},
		{
			name:   "lease_lapsed",
			change: `update enrollments set lease_expires_at=clock_timestamp() - interval '1 second' where id=$1`,
		},
		{
			name:          "enrollment_revoked",
			change:        `update enrollments set revoked_at=clock_timestamp() where id=$1`,
			wantLeaseLive: true,
			wantRevoked:   true,
		},
		{
			name: "lease_lapsed_during_outage",
			change: `with outage as (
				insert into broker_serving (process, last_serving_at, not_serving_after)
				values ('gone', clock_timestamp() - interval '10 minutes', interval '15 seconds'))
				update enrollments set lease_expires_at=clock_timestamp() - interval '1 minute' where id=$1`,
			wantListed: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hooked := make(chan error, 1)
			ts := newTestServerWith(t, func(deps *api.Deps) {
				api.SetBeforeLiveGrants(deps, func(ctx context.Context, id string) {
					var err error
					if row.change != "" {
						_, err = deps.Enroll.Store.Pool.Exec(ctx, row.change, id)
					}
					hooked <- err
				})
			})
			id, key := ts.newSessionEnrollment(t, "self-listing-"+row.name, "ada@example.com")
			granted := ts.requestAs(t, key, id, "WORKER_TOKEN")
			if granted.State != "granted" || granted.GrantID == nil {
				t.Fatalf("request WORKER_TOKEN = %+v, want a grant", granted)
			}

			status, body := ts.session(t, key, id, http.MethodGet, "/v1/enrollments/self", nil)
			if status != http.StatusOK {
				t.Fatalf("self listing = %d %s, want 200 after the proof and enrollment read succeeded", status, body)
			}
			select {
			case err := <-hooked:
				if err != nil {
					t.Fatalf("change the enrollment before listing: %v", err)
				}
			default:
				t.Fatal("the listing did not reach its enrollment-change hook")
			}

			var grantLive, leaseLive, revoked bool
			if err := ts.Store.Pool.QueryRow(t.Context(), `select
				g.revoked_at is null and g.expires_at > clock_timestamp(),
				e.lease_expires_at > clock_timestamp(), e.revoked_at is not null
				from grants g join enrollments e on e.id=g.enrollment_id where g.id=$1`, *granted.GrantID).
				Scan(&grantLive, &leaseLive, &revoked); err != nil {
				t.Fatalf("read the unswept grant and enrollment: %v", err)
			}
			if !grantLive || leaseLive != row.wantLeaseLive || revoked != row.wantRevoked {
				t.Fatalf("after the hook: grant live=%t, lease unexpired=%t, enrollment revoked=%t; want true, %t, %t",
					grantLive, leaseLive, revoked, row.wantLeaseLive, row.wantRevoked)
			}

			self := decode[struct {
				EnrollmentID string           `json:"enrollment_id"`
				Grants       []requests.Grant `json:"grants"`
			}](t, body)
			if self.EnrollmentID != id || self.Grants == nil {
				t.Fatalf("self listing = %s, want enrollment %s and a grants array", body, id)
			}
			if row.wantListed {
				if len(self.Grants) != 1 || self.Grants[0].ID != *granted.GrantID {
					t.Fatalf("self listing = %s, want only grant %s", body, *granted.GrantID)
				}
			} else if len(self.Grants) != 0 {
				t.Fatalf("self listing = %s, want no grants of the ended enrollment", body)
			}
		})
	}
}
