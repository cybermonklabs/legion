-- packages/envoy/internal/cipher/store/migrations/0067_github_event_subscriptions.up.sql
-- github_event_subscriptions holds, for each GitHub Event Streams subscription whose create the
-- airlock proxy carried, which secret, slot and installation made it (store
-- RecordGitHubEventSubscription). GitHub ties a subscription to the token identity that made it
-- and answers any other 404, so a later call by the subscription's id - its events, its read, its
-- delete - goes under the installation this row names, on whichever broker pod it reaches. A row
-- is kept two days from the write that made it, a day past GitHub's own expiry of a subscription:
-- each write deletes the rows older than that (recorded_at's index), so the table holds what the
-- last two days created and nothing grows without bound.
create table github_event_subscriptions (
  id text primary key check (id <> ''),
  secret text not null check (secret <> ''),
  slot text not null check (slot <> ''),
  account text not null,
  repository text not null,
  installation bigint not null check (installation >= 0),
  expires_at timestamptz,
  recorded_at timestamptz not null
);
create index github_event_subscriptions_recorded on github_event_subscriptions (recorded_at);
