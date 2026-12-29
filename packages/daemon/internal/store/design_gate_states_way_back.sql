-- Delete the queued state events of <PROJECT> that name a design gate's answer (designGate).
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- design_gate_states_way_back_test.go runs this artifact over a store.
delete from outbox
where kind = 'state_change' and exists (
    select 1 from jsonb_array_elements(payload->'changes') as moved(change)
    where moved.change->>'field' = 'designGate')
  and split_part(issue, '-', 1) = '<PROJECT>';
