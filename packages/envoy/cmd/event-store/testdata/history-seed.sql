-- The rows the history acceptance copies, in the shapes Dispatch writes them, spread from :base
-- for 30 days. Project HIST holds 50 issues with a spec each; project HOLD holds one project
-- document; one session holds a document of its own. Every table gets rows on both sides of its
-- cut; the events hold one row at the last microsecond before the dispatch cut, which falls inside
-- a microsecond, one at the first microsecond after it, and one whose text JSON must escape.
INSERT INTO projects (key, name, default_assignee) VALUES ('HIST', 'History', 'p@example.test'), ('HOLD', 'Held', 'p@example.test');

INSERT INTO issues (key, project_key, number, title, created_by, rank, created_at)
SELECT 'HIST-' || n, 'HIST', n, 'History issue ' || n, '{"kind":"person","id":"p@example.test"}', lpad(n::text, 4, '0'), :'base'::timestamptz
FROM generate_series(1, 50) n;

INSERT INTO artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
SELECT 'HIST-' || n, 'HIST', 'spec', 'Spec', 'doc', true, '{"kind":"person","id":"p@example.test"}', :'base'::timestamptz
FROM generate_series(1, 50) n;
INSERT INTO artifacts (project_key, slug, name, kind, created_by, created_at)
VALUES ('HOLD', 'notes', 'Notes', 'doc', '{"kind":"person","id":"p@example.test"}', :'base'::timestamptz);
INSERT INTO artifacts (session_id, slug, name, kind, created_by, created_at)
VALUES ('session-1', 'scratch', 'Scratch', 'doc', '{"kind":"session","id":"session-1"}', :'base'::timestamptz);

-- 12 versions of each of the 52 documents, with their text and a file's bytes, which the copy
-- leaves out.
INSERT INTO artifact_versions (artifact_id, number, markdown, content, mime, size, sha256, summary, created_at)
SELECT a.id, v, '# Version ' || v || E'\n\n' || repeat('body text ', 50), convert_to('bytes ' || v, 'UTF8'),
       'text/markdown', 500, md5(a.id::text || v), 'version ' || v,
       :'base'::timestamptz + (row_number() OVER (ORDER BY a.created_at, a.slug, a.issue_key, v)) * interval '69 minutes 17.123456 seconds'
FROM artifacts a CROSS JOIN generate_series(1, 12) v
WHERE a.project_key IN ('HIST', 'HOLD') OR a.session_id = 'session-1';

-- 6,000 issue events, 300 events of the documents, 60 project events, 12 session messages of no
-- owner, and one event of each other kind Dispatch writes with no owner.
INSERT INTO events (issue_key, seq, type, actor, payload, notify, created_at)
SELECT 'HIST-' || (n % 50 + 1), n / 50 + 1, 'comment.created', '{"kind":"session","id":"session-1"}',
       jsonb_build_object('body', 'comment ' || n, 'issue_key', 'HIST-' || (n % 50 + 1)), false,
       :'base'::timestamptz + n * interval '7 minutes 11.654321 seconds'
FROM generate_series(0, 5999) n;
INSERT INTO events (artifact_id, seq, type, actor, payload, notify, created_at)
SELECT a.id, s, 'artifact.version', '{"kind":"person","id":"p@example.test"}', jsonb_build_object('version', s), false,
       :'base'::timestamptz + (row_number() OVER (ORDER BY a.slug, a.issue_key, s)) * interval '2 hours 11 minutes'
FROM (SELECT id, slug, issue_key FROM artifacts WHERE project_key IN ('HIST', 'HOLD') OR session_id = 'session-1' ORDER BY created_at, slug, issue_key LIMIT 50) a
CROSS JOIN generate_series(1, 6) s;
INSERT INTO events (project_key, seq, type, actor, payload, notify, created_at)
SELECT 'HOLD', s, 'project.updated', '{"kind":"person","id":"p@example.test"}', '{}', false, :'base'::timestamptz + s * interval '11 hours'
FROM generate_series(1, 60) s;
INSERT INTO events (seq, type, actor, payload, notify, created_at)
SELECT s, 'agent.message', '{"kind":"session","id":"session-1"}', '{}', false, :'base'::timestamptz + s * interval '2 days'
FROM generate_series(1, 12) s;
-- Of no owner and no party, so copied: a priority's change, a group's change, and the published
-- references of a project's document. Of no owner and a session's, so not copied: the published
-- references of the session's own document, and a kind of no owner no list names.
INSERT INTO events (seq, type, actor, payload, notify, created_at)
SELECT 1, kind, '{"kind":"system","id":"block-index"}', payload, false, :'base'::timestamptz + n * interval '3 hours'
FROM (VALUES
  (1, 'priority.updated', '{"id":"priority-1","change":"ranked"}'::jsonb),
  (2, 'access_group.changed', '{"name":"reviewers","change":"member_added"}'::jsonb),
  (3, 'references.published', jsonb_build_object('artifact_id', (SELECT id FROM artifacts WHERE issue_key = 'HIST-1'), 'version', 1, 'version_event_id', 1)),
  (4, 'references.published', jsonb_build_object('artifact_id', (SELECT id FROM artifacts WHERE session_id = 'session-1'), 'version', 1, 'version_event_id', 1)),
  (5, 'session.state', '{"session":"session-1"}'::jsonb)
) AS ownerless(n, kind, payload);
INSERT INTO events (issue_key, seq, type, actor, payload, notify, created_at) VALUES
  ('HIST-1', 1000, 'comment.created', '{"kind":"session","id":"session-1"}', '{"edge":"before"}', false, :'dispatch_cut'::timestamptz),
  ('HIST-1', 1001, 'comment.created', '{"kind":"session","id":"session-1"}', '{"edge":"after"}', false, :'dispatch_cut'::timestamptz + interval '1 microsecond'),
  ('HIST-2', 1000, 'comment.created', '{"kind":"session","id":"session-1"}',
   jsonb_build_object('body', E'quote " backslash \\ tab \t newline \n bell \x07 é ☃ 🦀 \u2028'), false, :'base'::timestamptz + interval '1 day');

INSERT INTO handoffs (issue_key, phase, version, body, author, created_at)
SELECT 'HIST-' || (n % 50 + 1), 'plan', n / 50 + 1, '{"summary":"handoff ' || n || '"}', '{"kind":"session","id":"session-1"}',
       :'base'::timestamptz + n * interval '71 minutes 3.5 seconds'
FROM generate_series(0, 599) n;

INSERT INTO legion_observations (project, issue_key, field, value, observed_at)
SELECT 'HIST', CASE WHEN n % 10 = 0 THEN '' ELSE 'HIST-' || (n % 50 + 1) END, 'phase', to_jsonb('phase-' || n),
       :'base'::timestamptz + n * interval '14 minutes 23.333333 seconds'
FROM generate_series(0, 2999) n;

-- 300 step nodes and 20 plan nodes, each part of its issue, with an attribute or two, and 40
-- tuples of a node that no row holds.
INSERT INTO workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
SELECT 'step', 'HIST-' || (n % 50 + 1) || '/run-' || n, 'step', 'public', 'live',
       jsonb_build_object('issue', 'HIST-' || (n % 50 + 1), 'project', 'HIST', 'role', 'implementer'),
       :'base'::timestamptz + n * interval '2 hours 23 minutes', '{"kind":"session","id":"daemon"}', 0
FROM generate_series(0, 299) n;
INSERT INTO workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
SELECT 'plan', 'HIST-' || n || '/plan', 'plan', 'public', 'live', jsonb_build_object('issue', 'HIST-' || n, 'project', 'HIST'),
       :'base'::timestamptz + n * interval '1 day 9 hours', '{"kind":"session","id":"daemon"}', 0
FROM generate_series(1, 20) n;
INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
SELECT n.kind, n.id, 'part_of', 'issue', n.attributes ->> 'issue', n.made_at, n.made_by, 0 FROM workflow_nodes n
WHERE n.attributes ->> 'project' = 'HIST';
INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
SELECT n.kind, n.id, a, 'value', a || ' of ' || n.id, n.made_at + interval '3 minutes', n.made_by, 0
FROM workflow_nodes n CROSS JOIN unnest(ARRAY['role', 'model', 'started_at', 'ended_at', 'result', 'kind', 'task']) a
WHERE n.attributes ->> 'project' = 'HIST';
INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
SELECT 'step', 'gone-' || n, CASE WHEN n % 2 = 0 THEN 'part_of' ELSE 'role' END, CASE WHEN n % 2 = 0 THEN 'issue' ELSE 'value' END,
       CASE WHEN n % 2 = 0 THEN 'HIST-7' ELSE 'reviewer' END, :'base'::timestamptz + n * interval '17 hours', '{"kind":"session","id":"daemon"}', 0
FROM generate_series(1, 40) n;

-- Rows written before their cut that change after it. A step's cut is the first step.recorded, on
-- day 27; a plan's is the legion cut, on day 20.
-- - A step node made on the first day gains a rating on day 28, after the steps' cut, as a value
--   tuple records.
-- - A run made on day 2 ends on day 22: after the legion cut and before the steps', so its end is
--   history and the bus carries none of it.
-- - HIST-1's plan, version 1 when it is made, is written again as version 2 on day 21, every
--   attribute stated again; its summary's text before then is a quoted string.
-- - An event of day 24 is published on day 26, after the dispatch cut, and one of day 1 the second
--   after it is made.
UPDATE workflow_nodes SET attributes = attributes || '{"rating":"good"}' WHERE kind = 'step' AND id = 'HIST-1/run-0';
INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
VALUES ('step', 'HIST-1/run-0', 'rating', 'value', 'good', :'base'::timestamptz + interval '28 days', '{"kind":"session","id":"daemon"}', 0);
INSERT INTO workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
VALUES ('step', 'HIST-2/late-end', 'step', 'public', 'live',
        '{"issue":"HIST-2","project":"HIST","role":"implementer","result":"passed","ended_at":"2026-11-23T00:00:00Z"}',
        :'base'::timestamptz + interval '2 days', '{"kind":"session","id":"daemon"}', 0);
INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
SELECT 'step', 'HIST-2/late-end', kind, to_kind, to_id, at, '{"kind":"session","id":"daemon"}', 0
FROM (VALUES
  ('part_of', 'issue', 'HIST-2', :'base'::timestamptz + interval '2 days'),
  ('issue', 'value', 'HIST-2', :'base'::timestamptz + interval '2 days'),
  ('project', 'value', 'HIST', :'base'::timestamptz + interval '2 days'),
  ('role', 'value', 'implementer', :'base'::timestamptz + interval '2 days'),
  ('result', 'value', 'passed', :'base'::timestamptz + interval '22 days'),
  ('ended_at', 'value', '2026-11-23T00:00:00Z', :'base'::timestamptz + interval '22 days')
) AS run(kind, to_kind, to_id, at);
UPDATE workflow_nodes SET attributes = '{"issue":"HIST-1","project":"HIST","version":2,"source":"owner","tasks":["t1","t2"],"summary":"final"}'
WHERE kind = 'plan' AND id = 'HIST-1/plan';
INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
SELECT 'plan', 'HIST-1/plan', attribute, 'value', value, at, '{"kind":"session","id":"daemon"}', 0
FROM (VALUES
  ('issue', 'HIST-1', :'base'::timestamptz + interval '1 day 9 hours'),
  ('project', 'HIST', :'base'::timestamptz + interval '1 day 9 hours'),
  ('version', '1', :'base'::timestamptz + interval '1 day 9 hours'),
  ('source', 'default', :'base'::timestamptz + interval '1 day 9 hours'),
  ('tasks', '["t1"]', :'base'::timestamptz + interval '1 day 9 hours'),
  ('summary', '"draft"', :'base'::timestamptz + interval '1 day 9 hours'),
  ('issue', 'HIST-1', :'base'::timestamptz + interval '21 days'),
  ('project', 'HIST', :'base'::timestamptz + interval '21 days'),
  ('version', '2', :'base'::timestamptz + interval '21 days'),
  ('source', 'owner', :'base'::timestamptz + interval '21 days'),
  ('tasks', '["t1","t2"]', :'base'::timestamptz + interval '21 days'),
  ('summary', 'final', :'base'::timestamptz + interval '21 days')
) AS plan(attribute, value, at);
INSERT INTO events (issue_key, seq, type, actor, payload, notify, created_at, published_at) VALUES
  ('HIST-3', 1000, 'comment.created', '{"kind":"session","id":"session-1"}', '{"published":"later"}', true,
   :'base'::timestamptz + interval '24 days', :'base'::timestamptz + interval '26 days'),
  ('HIST-3', 1001, 'comment.created', '{"kind":"session","id":"session-1"}', '{"published":"at once"}', true,
   :'base'::timestamptz + interval '1 day', :'base'::timestamptz + interval '1 day 1 second');
