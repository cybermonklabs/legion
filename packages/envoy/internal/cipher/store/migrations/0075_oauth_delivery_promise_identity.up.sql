alter table oauth_delivery_promises
  add column registration uuid,
  add column stream_lifetime text,
  add column stream_sequence bigint,
  add column transport text,
  add column write_variant text,
  add column disposition text not null default 'pending';

-- A pre-cutover settled row did not distinguish successful write from proved
-- cancellation. Preserve terminality without fabricating either outcome.
update oauth_delivery_promises set disposition = 'legacy_settled' where settled_at is not null;

alter table oauth_delivery_promises
  add constraint oauth_delivery_promise_state check (
    disposition in ('pending', 'accepted', 'unsent', 'fenced_unknown', 'legacy_settled')
    and (settled_at is null) = (disposition = 'pending')
  ),
  add constraint oauth_delivery_promise_identity check (
    (registration is null and stream_lifetime is null and stream_sequence is null and transport is null and write_variant is null)
    or (registration is not null and stream_lifetime is not null and stream_lifetime <> '' and stream_sequence is not null and stream_sequence > 0
      and transport is not null and transport in ('nats','socket') and write_variant is not null and write_variant in ('frame','notice'))
  ),
  -- Frame and oversized notice are alternative writes of the same source to
  -- the same recipient. The exact write variant is recorded on the attempt;
  -- neither variant may bypass the other's non-retryable disposition.
  add constraint oauth_delivery_promise_one_output unique (registration, stream_lifetime, stream_sequence, transport);
