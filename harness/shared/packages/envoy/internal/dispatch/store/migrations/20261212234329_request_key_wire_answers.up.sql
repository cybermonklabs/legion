-- replaces: 20261212234329_request_key_wire_answers.up.sql sha256:19dc0f0fcb2447cfda033b9a52b7c8ca0c3d566fd3c32a964591c5d4bb2d411e
-- replaces: 20261212234329_request_key_wire_answers.up.sql sha256:0abfc43ee97647953a8e5c4059ed0145b9dc36e5d998f09ab6cb5a36c1ea3310
create function request_keys_wire_answer() returns trigger
language plpgsql as $$
declare
    marker text;
    envelope json;
    value json;
    audience json;
    line text;
    member text;
    members text[] := '{}';
begin
    marker := new.headers -> 'Dispatch-Canonical-Write-Value' ->> 0;
    if marker is null then
        return new;
    end if;

    if new.response is not null then
        -- json, unlike jsonb, retains the value's spelling, escapes, order and numbers.
        envelope := convert_from(new.response, 'UTF8')::json;
        value := envelope -> 'value';
        audience := envelope -> 'write_recipients';
        if value is null or json_typeof(audience) is distinct from 'object' then
            raise exception 'request key wire repair: marked answer lacks its value or recipient object'
                using errcode = '22023';
        end if;
        new.headers := new.headers || jsonb_build_object(
            'successor value write recipients', jsonb_build_array(audience::text));
        if marker = 'No Content' then
            if json_typeof(value) <> 'null' then
                raise exception 'request key wire repair: marked 204 holds a non-null value'
                    using errcode = '22023';
            end if;
            new.response := ''::bytea;
        else
            -- WriteJSON's encoder ended the original answer with one newline.
            new.response := convert_to(value::text || E'\n', 'UTF8');
        end if;
    end if;

    new.headers := new.headers - 'Dispatch-Canonical-Write-Value' - 'Preference-Applied' - 'Content-Length';
    if marker = 'No Content' then
        new.status := 204;
        new.headers := new.headers - 'Content-Type';
    end if;

    -- The old reader replaces Vary, including the two members its outer layers set.
    for line in select jsonb_array_elements_text(coalesce(new.headers -> 'Vary', '[]'::jsonb))
    loop
        foreach member in array string_to_array(line, ',')
        loop
            member := btrim(member);
            if member <> '' and not exists (select 1 from unnest(members) existing where lower(existing) = lower(member)) then
                members := array_append(members, member);
            end if;
        end loop;
    end loop;
    foreach member in array array['Accept-Encoding', 'Dispatch-Trees', 'Prefer']
    loop
        if not exists (select 1 from unnest(members) existing where lower(existing) = lower(member)) then
            members := array_append(members, member);
        end if;
    end loop;
    new.headers := new.headers || jsonb_build_object('Vary', jsonb_build_array(array_to_string(members, ', ')));
    return new;
end;
$$;

-- The trigger also covers a writer that settled after the backfill's snapshot, including
-- a post-rebuild process that stays up after every fixed process has stopped.
create trigger request_keys_wire_answer
before insert or update of status, headers, response on request_keys
for each row execute function request_keys_wire_answer();

update request_keys set headers = headers
where headers ? 'Dispatch-Canonical-Write-Value';
