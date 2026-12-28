package store

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// ReadPolicyRows is the Cedar rows of revision. A profile with no private kind reads back with no
// private_kind member at all, never as the JSON value null: rows are compared and hashed, and
// policyrev.ProfileRow omits the field only while it is empty.
func ReadPolicyRows(ctx context.Context, q PolicyQueryer, revision int64) (policyrev.Rows, error) {
	var rows policyrev.Rows
	err := q.QueryRow(ctx, `select
		(select json_agg(c order by c.name collate "C") from (
			select name,store_id,attributes from cedar_credentials
			where added_revision <= $1 and (removed_revision is null or removed_revision > $1)
		) c),
		(select json_agg(case when p.private_kind is null then to_jsonb(p) - 'private_kind' else to_jsonb(p) end order by p.name collate "C") from (
			select name,credential,github,allow,proxy_kind,private_kind,tier,binding_app_id,converted_digest,converted_content from cedar_profiles
			where added_revision <= $1 and (removed_revision is null or removed_revision > $1)
		) p),
		(select json_agg(p order by p.id collate "C") from (
			select id,effect,credentials,text from cedar_policies
			where added_revision <= $1 and (removed_revision is null or removed_revision > $1)
		) p)
		where $1=0 or exists(select 1 from policy_revisions where revision=$1)`, revision).Scan(&rows.Credentials, &rows.Profiles, &rows.Policies)
	if err != nil {
		return policyrev.Rows{}, fmt.Errorf("read Cedar rows at revision %d: %w", revision, err)
	}
	return rows, nil
}

// ReadServedCredentials is the credential that the live rows serve each name from: each profile's own,
// and for each other credential itself. It reads what q's snapshot holds committed, whatever revision
// this process publishes.
func ReadServedCredentials(ctx context.Context, q PolicyQueryer) (map[string]string, error) {
	var credentials map[string]string
	err := q.QueryRow(ctx, `select coalesce(jsonb_object_agg(served.name, served.credential), '{}'::jsonb) from (
			select name, credential from cedar_profiles where removed_revision is null
			union all
			select c.name, c.name from cedar_credentials c where c.removed_revision is null
				and not exists (select 1 from cedar_profiles p where p.name = c.name and p.removed_revision is null)
		) served`).Scan(&credentials)
	if err != nil {
		return nil, fmt.Errorf("read the credential each live name is served from: %w", err)
	}
	return credentials, nil
}

// ReadLastProfileRows is, for each of names, the newest row each credential has held of that profile,
// whether it is live or was removed. A name that no revision held has none.
func ReadLastProfileRows(ctx context.Context, q PolicyQueryer, names []string) ([]policyrev.ProfileRow, error) {
	var rows []policyrev.ProfileRow
	err := q.QueryRow(ctx, `select json_agg(case when p.private_kind is null then to_jsonb(p) - 'private_kind' else to_jsonb(p) end) from (
			select distinct on (name, credential)
				name,credential,github,allow,proxy_kind,private_kind,tier,binding_app_id,converted_digest,converted_content from cedar_profiles
			where name = any($1::text[])
			order by name, credential, added_revision desc
		) p`, names).Scan(&rows)
	if err != nil {
		return nil, fmt.Errorf("read the last rows of %d profiles: %w", len(names), err)
	}
	return rows, nil
}

func writePolicyItems(ctx context.Context, tx pgx.Tx, id uuid.UUID, revision int64, change policyrev.PolicyChange) error {
	revisionText, changeID := policyrev.Head{Revision: revision}.RevisionString(), id.String()
	audit := func(item, key, op string) error {
		_, err := tx.Exec(ctx, `insert into audit(kind,actor,detail) values ('policy.item.changed',$1,
			jsonb_build_object('policy_revision',$2::text,'change_id',$3::text,'item',$4::text,'key',$5::text,'op',$6::text,'via',$7::text))`,
			change.Author, revisionText, changeID, item, key, op, change.Via)
		return err
	}
	for _, row := range change.Put.Credentials {
		if err := closePolicyItem(ctx, tx, "credential", row.Name, revision, false); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into cedar_credentials(name,added_revision,store_id,attributes,change_id)
			values ($1,$2,$3,$4,$5)`, row.Name, revision, row.StoreID, row.Attributes, id); err != nil {
			return err
		}
		if err := audit("credential", row.Name, "put"); err != nil {
			return err
		}
	}
	for _, row := range change.Put.Profiles {
		if err := closePolicyItem(ctx, tx, "profile", row.Name, revision, false); err != nil {
			return err
		}
		// A private kind given as the JSON value null is the profile with none, so it is stored
		// as SQL null and reads back absent (ReadPolicyRows).
		if _, err := tx.Exec(ctx, `insert into cedar_profiles(name,added_revision,credential,github,allow,proxy_kind,private_kind,tier,binding_app_id,converted_digest,converted_content,change_id)
			values ($1,$2,$3,coalesce($4::jsonb,'null'),$5,$6,nullif($7::jsonb,'null'::jsonb),$8,$9,$10,$11,$12)`,
			row.Name, revision, row.Credential, row.GitHub, row.Allow, row.ProxyKind, row.PrivateKind, row.Tier, row.BindingAppID, row.ConvertedDigest, row.ConvertedContent, id); err != nil {
			return err
		}
		if err := audit("profile", row.Name, "put"); err != nil {
			return err
		}
	}
	for _, row := range change.Put.Policies {
		if err := closePolicyItem(ctx, tx, "policy", row.ID, revision, false); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into cedar_policies(id,added_revision,effect,credentials,text,change_id)
			values ($1,$2,$3,coalesce($4::text[],'{}'),$5,$6)`, row.ID, revision, row.Effect, row.Credentials, row.Text, id); err != nil {
			return err
		}
		if err := audit("policy", row.ID, "put"); err != nil {
			return err
		}
	}
	for _, row := range change.Removed {
		if err := closePolicyItem(ctx, tx, row.Item, row.Key, revision, true); err != nil {
			return err
		}
		if err := audit(row.Item, row.Key, "remove"); err != nil {
			return err
		}
	}
	return nil
}

func closePolicyItem(ctx context.Context, tx pgx.Tx, item, key string, revision int64, mustExist bool) error {
	var query string
	switch item {
	case "credential":
		query = `update cedar_credentials set removed_revision=$2 where name=$1 and removed_revision is null`
	case "profile":
		query = `update cedar_profiles set removed_revision=$2 where name=$1 and removed_revision is null`
	case "policy":
		query = `update cedar_policies set removed_revision=$2 where id=$1 and removed_revision is null`
	default:
		return fmt.Errorf("unknown policy item %q", item)
	}
	tag, err := tx.Exec(ctx, query, key, revision)
	if err != nil {
		return err
	}
	if mustExist && tag.RowsAffected() == 0 {
		return fmt.Errorf("policy %s %q is not live: %w", item, key, pgx.ErrNoRows)
	}
	return nil
}
