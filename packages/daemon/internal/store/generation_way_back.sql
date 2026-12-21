-- A state change with no fields is invalid, and other fields must still reach Dispatch.
begin;
delete from outbox
where kind = 'state_change' and issue = '<PROJECT>'
  and payload @> '{"changes":[{"field":"generation"}]}'
  and not exists (
    select 1 from jsonb_array_elements(payload->'changes') as moved(change)
    where moved.change->>'field' <> 'generation');
update outbox set payload = jsonb_set(payload, '{changes}', (
    select jsonb_agg(remaining.change order by remaining.place)
    from jsonb_array_elements(payload->'changes') with ordinality as remaining(change, place)
    where remaining.change->>'field' <> 'generation'))
where kind = 'state_change' and issue = '<PROJECT>'
  and payload @> '{"changes":[{"field":"generation"}]}';
commit;
