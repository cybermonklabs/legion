-- 20261223090104_artifact_versions_authors_shape.up.sql
--
-- artifact_versions.authors holds the actors a version credits, which the Go readers of a version
-- decode into []model.Actor with json.Unmarshal (refs/graph.go, docs/mutation.go), and which
-- recipients.DocumentCreditsSQL reads with jsonb_array_elements. This guard refuses every value
-- of authors that json.Unmarshal into []model.Actor refuses, and a few shapes that Go accepts and
-- no writer writes, so a value that no reader can decode cannot be stored.
--
-- artifact_versions_authors_refusal is the one rule, which the trigger below and the read of
-- 20261223090105_artifact_versions_authors_validated both call: null where the value decodes,
-- else what it refuses. It keeps JSON null, which a writer stores for a nil list and every reader
-- reads as no authors, and a JSON array of JSON objects in which each key is exactly the JSON name
-- of a field of model.Actor, and each value is of a JSON type that its field decodes from, or JSON
-- null, which Go decodes into every field:
--   - kind, id, owner, service and project, a string; proven, a boolean;
--   - origin, an object of model.ActorOrigin's host, machine, cwd, tmux, pane and session_title,
--     each a string;
--   - act, an object of model.ActorAct's session, token_id, token_name, agent and run, each a
--     string, session_proven, a boolean, and scopes, an array of strings or JSON null, which Go
--     reads as "".
-- It refuses every other value: one that is neither a JSON array nor JSON null, which
-- DocumentCreditsSQL refuses too; an element that is not an object, JSON null among them, which Go
-- reads as an empty actor; a field of another JSON type; and every key that is not exactly a
-- field's name, at each of the three levels. Go matches a key to a field by Unicode case folding
-- (U+017F matches s, the Kelvin sign U+212A matches k), and decodes the value of a key that names no
-- field, which it refuses past 10,000 levels of nesting: the closed set of keys refuses all of
-- these, and production and json.Marshal hold no other key. A later change that removes a field of
-- model.Actor, model.ActorOrigin or model.ActorAct keeps it in this rule until no build that writes
-- it serves.
--
-- The trigger artifact_versions_authors_shape runs the rule before each insert of a version and
-- each update of its authors, and refuses the row (SQLSTATE 23514) with the refusal. It is a trigger
-- and not a check constraint, since adding a constraint, also NOT VALID, takes ACCESS EXCLUSIVE on
-- artifact_versions, which long reads hold (store/migration_locks_test.go). create trigger and
-- enable always trigger each take SHARE ROW EXCLUSIVE on artifact_versions, briefly, under the
-- runner's lock_timeout: a write of a version waits behind them, and no read does.
--
-- The trigger is enabled always, as 20261213074229_comment_list_marks enables its guards, so a
-- session whose session_replication_role is replica passes it no more than a check constraint. A
-- logical replication subscriber's apply worker writes under session_replication_role = replica, so
-- the trigger fires on the rows it applies; an operator who subscribes a database to this one
-- disables it on the subscriber first. A data-only restore with --disable-triggers turns it back on
-- with ENABLE TRIGGER ALL, which leaves it firing in ordinary sessions only, so
-- `alter table artifact_versions enable always trigger artifact_versions_authors_shape` runs again
-- after such a restore. Both functions name the rule with public and run with
-- search_path = pg_catalog, public, since a data-only restore and a subscriber's apply worker run
-- with an empty search_path.
--
-- The release before this one writes only lists of actors that json.Marshal encodes, or JSON null
-- (docs/mutation.go's versionInsert), which the rule keeps, so the guard refuses none of its writes
-- while both serve. Rolling back past it is an image rollback alone, with the trigger left in place;
-- the .down.sql drops the trigger and the two functions.
create function public.artifact_versions_authors_refusal(authors jsonb) returns text
language plpgsql immutable strict
set search_path = pg_catalog, public
as $$
declare
  actor jsonb;
  at text;
  field text;
  part jsonb;
  scopes jsonb;
begin
  if jsonb_typeof(authors) = 'null' then
    return null;
  end if;
  if jsonb_typeof(authors) <> 'array' then
    return format('the value is a JSON %s, not an array or null', jsonb_typeof(authors));
  end if;
  for place in 0 .. jsonb_array_length(authors) - 1 loop
    actor := authors -> place;
    at := format('authors[%s]', place);
    if jsonb_typeof(actor) <> 'object' then
      return format('%s is a JSON %s, not an object', at, jsonb_typeof(actor));
    end if;
    if actor - '{kind,id,owner,service,project,proven,origin,act}'::text[] <> '{}' then
      return format('%s holds the key %s, which is not a field of model.Actor', at,
        (select to_jsonb(k)::text from jsonb_object_keys(actor - '{kind,id,owner,service,project,proven,origin,act}'::text[]) k limit 1));
    end if;
    foreach field in array '{kind,id,owner,service,project}'::text[] loop
      if jsonb_typeof(actor -> field) not in ('string', 'null') then
        return format('%s.%s is a JSON %s, not a string or null', at, field, jsonb_typeof(actor -> field));
      end if;
    end loop;
    if jsonb_typeof(actor -> 'proven') not in ('boolean', 'null') then
      return format('%s.proven is a JSON %s, not a boolean or null', at, jsonb_typeof(actor -> 'proven'));
    end if;

    part := actor -> 'origin';
    if jsonb_typeof(part) = 'object' then
      if part - '{host,machine,cwd,tmux,pane,session_title}'::text[] <> '{}' then
        return format('%s.origin holds the key %s, which is not a field of model.ActorOrigin', at,
          (select to_jsonb(k)::text from jsonb_object_keys(part - '{host,machine,cwd,tmux,pane,session_title}'::text[]) k limit 1));
      end if;
      foreach field in array '{host,machine,cwd,tmux,pane,session_title}'::text[] loop
        if jsonb_typeof(part -> field) not in ('string', 'null') then
          return format('%s.origin.%s is a JSON %s, not a string or null', at, field, jsonb_typeof(part -> field));
        end if;
      end loop;
    elsif jsonb_typeof(part) <> 'null' then
      return format('%s.origin is a JSON %s, not an object or null', at, jsonb_typeof(part));
    end if;

    part := actor -> 'act';
    if jsonb_typeof(part) = 'object' then
      if part - '{session,token_id,token_name,agent,run,session_proven,scopes}'::text[] <> '{}' then
        return format('%s.act holds the key %s, which is not a field of model.ActorAct', at,
          (select to_jsonb(k)::text from jsonb_object_keys(part - '{session,token_id,token_name,agent,run,session_proven,scopes}'::text[]) k limit 1));
      end if;
      foreach field in array '{session,token_id,token_name,agent,run}'::text[] loop
        if jsonb_typeof(part -> field) not in ('string', 'null') then
          return format('%s.act.%s is a JSON %s, not a string or null', at, field, jsonb_typeof(part -> field));
        end if;
      end loop;
      if jsonb_typeof(part -> 'session_proven') not in ('boolean', 'null') then
        return format('%s.act.session_proven is a JSON %s, not a boolean or null', at, jsonb_typeof(part -> 'session_proven'));
      end if;
      scopes := part -> 'scopes';
      if jsonb_typeof(scopes) = 'array' then
        for scope in 0 .. jsonb_array_length(scopes) - 1 loop
          if jsonb_typeof(scopes -> scope) not in ('string', 'null') then
            return format('%s.act.scopes[%s] is a JSON %s, not a string or null', at, scope, jsonb_typeof(scopes -> scope));
          end if;
        end loop;
      elsif jsonb_typeof(scopes) <> 'null' then
        return format('%s.act.scopes is a JSON %s, not an array or null', at, jsonb_typeof(scopes));
      end if;
    elsif jsonb_typeof(part) <> 'null' then
      return format('%s.act is a JSON %s, not an object or null', at, jsonb_typeof(part));
    end if;
  end loop;
  return null;
end;
$$;

create function public.artifact_versions_authors_shape() returns trigger
language plpgsql
set search_path = pg_catalog, public
as $$
declare
  refusal text := public.artifact_versions_authors_refusal(new.authors);
begin
  if refusal is not null then
    raise exception using
      errcode = 'check_violation',
      message = 'artifact_versions.authors does not decode into []model.Actor: ' || refusal;
  end if;
  return new;
end;
$$;

create trigger artifact_versions_authors_shape
  before insert or update of authors on artifact_versions
  for each row execute function public.artifact_versions_authors_shape();

alter table artifact_versions enable always trigger artifact_versions_authors_shape;
