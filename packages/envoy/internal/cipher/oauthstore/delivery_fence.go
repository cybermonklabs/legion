package oauthstore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

var ErrDeliveryFenceRefused = errors.New("oauthstore: exact Pod fence not proved")

// FenceDeliveryPod first stops reuse of the verified UID, under the same lock as
// opening admissions and journal begins. It settles nothing without the exact receipt.
func (s *Store) FenceDeliveryPod(ctx context.Context, publisher, issuer, namespace, fencer string, receipt *oauthwire.DeliveryFenceReceipt) (out oauthwire.DeliveryFenceResponse, err error) {
	if issuer == "" || namespace == "" || fencer == "" { return out,ErrDeliveryFenceRefused }
	ctx,err = s.BeginTX(ctx)
	if err != nil { return out,err }
	defer s.Rollback(ctx)
	db := s.db(ctx)
	t := &out.Target
	err = db.QueryRow(ctx,`select pod_issuer, pod_namespace, pod_name, pod_uid, pod_account, pod_container
		from oauth_delivery_publishers where id = $1 and pod_issuer = $2 and pod_namespace = $3`,publisher,issuer,namespace).
		Scan(&t.Issuer,&t.Namespace,&t.Name,&t.UID,&t.Account,&t.Container)
	if errors.Is(err,pgx.ErrNoRows) { return out,ErrDeliveryFenceRefused }
	if err != nil { return out,err }
	if t.UID == "" || t.Name == "" || t.Account == "" || t.Container == "" || fencer == t.Account { return out,ErrDeliveryFenceRefused }
	if err := s.lockDeliveryPod(ctx,identity.PodIdentity{IssuerURL:t.Issuer,UID:t.UID}); err != nil { return out,err }
	if receipt != nil {
		if err := receipt.Validate(*t); err != nil { return out,ErrDeliveryFenceRefused }
	}
	if receipt == nil {
		if _,err := db.Exec(ctx,`insert into oauth_delivery_pod_retirements (pod_issuer,pod_uid)
			values ($1,$2) on conflict (pod_issuer,pod_uid) do nothing`,t.Issuer,t.UID); err != nil { return out,err }
	}
	if err := db.QueryRow(ctx,`select receipt is not null from oauth_delivery_pod_retirements where pod_issuer = $1 and pod_uid = $2`,t.Issuer,t.UID).Scan(&out.Fenced); err != nil {
		if errors.Is(err,pgx.ErrNoRows) { return out,ErrDeliveryFenceRefused }
		return out,err
	}
	if receipt != nil && !out.Fenced {
		sealed,err := json.Marshal(struct {
			Fencer string `json:"fencer"`
			oauthwire.DeliveryFenceReceipt
		}{fencer,*receipt})
		if err != nil { return out,err }
		if _,err := db.Exec(ctx,`update oauth_delivery_pod_retirements set receipt = $3
			where pod_issuer = $1 and pod_uid = $2`,t.Issuer,t.UID,sealed); err != nil { return out,err }
		if _,err := db.Exec(ctx,`update oauth_delivery_promises p set disposition = 'fenced_unknown', settled_at = clock_timestamp()
			from oauth_delivery_publishers pub where pub.id = p.publisher and pub.pod_issuer = $1 and pub.pod_uid = $2
			and p.disposition = 'pending'`,t.Issuer,t.UID); err != nil { return out,err }
		out.Fenced = true
	}
	return out,s.Commit(ctx)
}
