-- This migration carries no way back. Drain pending done closes before rollback.
alter table status_write_ids
  add column exact_basis text,
  add column exact_guard jsonb,
  add column exact_actor text,
  add column exact_guarded boolean not null default false,
  add constraint status_write_exact_basis_shape check (
    case exact_basis
      when 'none' then exact_actor is not null and exact_actor <> '' and exact_guard is null and not exact_guarded
      when 'offer' then exact_actor is not null and exact_actor <> '' and exact_guard is not null
        and jsonb_typeof(exact_guard) = 'object'
        and coalesce(exact_guard->>'issue_key' = issue, false)
        and coalesce(exact_guard->>'ask_id' <> '' and exact_guard->>'basis' <> '', false)
      else exact_basis is null and exact_actor is null and exact_guard is null and not exact_guarded
    end
  );
