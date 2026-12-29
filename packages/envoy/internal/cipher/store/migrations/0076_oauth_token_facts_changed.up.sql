create function oauth_token_requested_at(raw text) returns timestamptz
  language plpgsql stable set search_path = pg_catalog, pg_temp as $$
begin
  return coalesce(raw::timestamptz, '-infinity');
exception when data_exception then
  return '-infinity';
end
$$;

create or replace trigger oauth_narrowed_access_tokens_changed_facts after update of request on oauth_narrowed_access_tokens for each row
  when ((old.request #>> '{session,extra,session}') <> '')
  execute function keep_oauth_token_facts();
create or replace trigger oauth_access_tokens_changed_facts after update of request on oauth_access_tokens for each row
  when ((old.request #>> '{session,extra,session}') <> '')
  execute function keep_oauth_token_facts();
