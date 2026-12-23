-- Keep existing publisher rows and their promises. Rows admitted without a verified Pod
-- cannot authorize new sends, and this migration does not settle any of their promises.
alter table oauth_delivery_publishers
  add column pod_issuer text,
  add column pod_account text,
  add column pod_namespace text,
  add column pod_name text,
  add column pod_uid text,
  add column pod_container text,
  add column superseded_at timestamptz,
  add constraint oauth_delivery_publisher_pod_identity check (
    (pod_issuer is null and pod_account is null and pod_namespace is null and pod_name is null and pod_uid is null and pod_container is null)
    or (pod_issuer is not null and pod_account is not null and pod_namespace is not null
      and pod_name is not null and pod_uid is not null and pod_container is not null
      and least(length(pod_issuer), length(pod_account), length(pod_namespace), length(pod_name), length(pod_uid), length(pod_container)) > 0)
  );

create unique index oauth_delivery_publisher_pod_current
  on oauth_delivery_publishers (pod_issuer, pod_uid)
  where pod_uid is not null and superseded_at is null;

-- Only the separate fencer operation may insert a retirement or record its receipt.
create table oauth_delivery_pod_retirements (
  pod_issuer text not null,
  pod_uid text not null,
  receipt jsonb,
  primary key (pod_issuer, pod_uid)
);
