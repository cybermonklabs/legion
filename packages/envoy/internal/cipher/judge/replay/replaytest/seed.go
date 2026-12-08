// Package replaytest builds person-decision history through the real request machine.
package replaytest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// Fixture describes one decision each day, alternating grants and refusals.
// Until is the replay window's exclusive end; day 30 lies outside its 30 days.
// The caller must keep other writers paused while the audit timestamp default moves.
type Fixture struct {
	Store               *store.Store
	Machine             *requests.Machine
	Page                store.BrowserSessionRef
	Until               time.Time
	Days                int
	Name, Requester     string
	Lifetime            int
	Reason              func(int) string
	Projects, Locations []string
}

// Decision identifies a person decision without retaining a credential.
type Decision struct {
	ID      string `json:"id"`
	Day     int    `json:"day"`
	Granted bool   `json:"granted"`
	Reason  string `json:"-"`
}

// SeedMonth creates and decides the fixture's requests, preserving the installed
// audit timestamp default even when a request or decision fails.
func SeedMonth(ctx context.Context, f Fixture) (out []Decision, err error) {
	var original string
	if err = f.Store.Pool.QueryRow(ctx, `select pg_get_expr(d.adbin,d.adrelid) from pg_attrdef d join pg_attribute a on a.attrelid=d.adrelid and a.attnum=d.adnum where d.adrelid='audit'::regclass and a.attname='at'`).Scan(&original); err != nil {
		return nil, err
	}
	defer func() {
		_, restore := f.Store.Pool.Exec(context.WithoutCancel(ctx), `alter table audit alter column at set default `+original)
		if err == nil {
			err = restore
		}
	}()
	out = make([]Decision, 0, f.Days)
	for k := range f.Days {
		at := f.Until.Add(-time.Duration(k)*24*time.Hour - 30*time.Minute)
		if _, err = f.Store.Pool.Exec(ctx, fmt.Sprintf(`alter table audit alter column at set default '%s'::timestamptz`, at.UTC().Format(time.RFC3339))); err != nil {
			return nil, err
		}
		key, e := proof.NewKey()
		if e != nil {
			return nil, e
		}
		thumb, e := proof.Thumbprint(&key.PublicKey)
		if e != nil {
			return nil, e
		}
		credential, enrollment := uuid.NewString(), uuid.NewString()
		if _, err = f.Store.Pool.Exec(ctx, `insert into launcher_credentials (id,operator,host,key_thumbprint,public_jwk,expires_at) values ($1,$2,'replay-fixture',$3,'{}',now()+interval '30 days')`, credential, f.Requester, thumb); err != nil {
			return nil, err
		}
		// A session naming no project holds the empty list, as enroll's insert writes it.
		if _, err = f.Store.Pool.Exec(ctx, `insert into enrollments (id,kind,runtime_id,operator,thumbprint,launcher_credential_id,lease_expires_at,projects) values ($1,'session',$6,$2,$3,$4,now()+interval '1 hour',coalesce($5::text[], '{}'))`, enrollment, f.Requester, thumb, credential, f.Projects, "replay-"+enrollment); err != nil {
			return nil, err
		}
		reason := f.Reason(k)
		signed, e := record.Sign(key, f.Machine.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: f.Name, Actions: []string{"inject"}, Locations: f.Locations}}, reason, "", &f.Lifetime, time.Now())
		if e != nil {
			return nil, e
		}
		created, e := f.Machine.Create(ctx, enrollment, signed, "")
		if e != nil {
			return nil, e
		}
		if created.State != "pending" || created.RecordID == nil {
			return nil, fmt.Errorf("fixture request is %s, want pending", created.State)
		}
		_, digest, e := f.Machine.RecordScope(ctx, *created.RecordID)
		if e != nil {
			return nil, e
		}
		if _, err = f.Machine.ApplyPageDecision(ctx, *created.RecordID, k%2 == 0, f.Page, digest); err != nil {
			return nil, err
		}
		out = append(out, Decision{ID: created.ID, Day: k, Granted: k%2 == 0, Reason: reason})
	}
	return out, nil
}

// BrowserSession creates the owner's authenticated approval-page session.
func BrowserSession(ctx context.Context, st *store.Store, owner string) (store.BrowserSessionRef, error) {
	page := store.BrowserSessionRef{Hash: sha256.Sum256([]byte(uuid.NewString())), Login: owner}
	err := st.CreateBrowserSession(ctx, store.BrowserSignIn{Hash: page.Hash, Login: owner, Expires: time.Now().Add(time.Hour), Account: store.IssuerSubject{Issuer: "https://accounts.google.com", Subject: "replay-fixture-" + owner}})
	return page, err
}
