-- Clear the kept look of each claim of a running issue of <PROJECT>.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-whose-check-report-names-its-check.md.
-- check_look_way_back_test.go runs this artifact over a store.
UPDATE claims AS c
SET serving_check_look = 0, serving_check_opened_at = NULL
FROM issues AS i
WHERE c.issue = i.key
  AND i.project = '<PROJECT>'
  AND i.phase <> 'done';
