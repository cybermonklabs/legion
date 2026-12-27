-- Give the kind ordinary to the queued admission status writes of <PROJECT>.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-holds-a-first-turn-for-its-admission-write.md.
-- admission_write_way_back_test.go runs this artifact over a store.
update outbox set payload = jsonb_set(payload - 'admissionGeneration', '{kind}', '"ordinary"')
  where kind = 'dispatch_status' and project = '<PROJECT>' and payload->>'kind' = 'admission';
