-- The rows the history acceptance copies, in the shapes Dispatch writes them, spread from :base
-- for 30 days. Project HIST holds 50 issues with a spec each; project HOLD holds one project
-- document; one session holds a document of its own. Every table gets rows on both sides of its
-- cut; the events hold one row a microsecond before the dispatch cut and one at it, the row the
-- oldest stored Dispatch message carries, one written after that row whose message expired from the
-- stream, one inside the margin whose message is stored, and one whose text JSON must escape.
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
-- The bus never carries an event with no owner, so the copy takes the kinds it keeps up to its own
-- start: a priority's change on day 28, after the dispatch cut, is copied; a group's change dated
-- 2099, after the copy's start, is not.
INSERT INTO events (seq, type, actor, payload, notify, created_at) VALUES
  (2, 'priority.updated', '{"kind":"person","id":"p@example.test"}', '{"id":"priority-2","change":"created"}', false,
   :'base'::timestamptz + interval '28 days'),
  (2, 'access_group.changed', '{"kind":"person","id":"p@example.test"}', '{"name":"later","change":"created"}', false,
   '2099-01-01T00:00:00Z');
INSERT INTO events (issue_key, seq, type, actor, payload, notify, created_at) VALUES
  ('HIST-1', 1000, 'comment.created', '{"kind":"session","id":"session-1"}', '{"edge":"before"}', false, :'dispatch_cut'::timestamptz),
  ('HIST-1', 1001, 'comment.created', '{"kind":"session","id":"session-1"}', '{"edge":"after"}', false, :'dispatch_cut'::timestamptz + interval '1 microsecond'),
  ('HIST-2', 1000, 'comment.created', '{"kind":"session","id":"session-1"}',
   jsonb_build_object('body', E'quote " backslash \\ tab \t newline \n bell \x07 é ☃ 🦀 \u2028'), false, :'base'::timestamptz + interval '1 day');
-- The oldest message on Dispatch's lanes carries HIST-1 999, written 25 days and 0.654321 s in and
-- published 90 s later. HIST-2 2000 is written 30 s after it, and its message was published before it
-- and expired before the writer started: the bus does not hold it, so the copy must. HIST-3 2000 is
-- written 5 minutes after that publish, inside the margin, and its message is stored too.
INSERT INTO events (issue_key, seq, type, actor, payload, notify, created_at) VALUES
  ('HIST-1', 999, 'comment.created', '{"kind":"session","id":"session-1"}', '{"oldest":"stored"}', false,
   :'base'::timestamptz + interval '25 days 0.654321 seconds'),
  ('HIST-2', 2000, 'comment.created', '{"kind":"session","id":"session-1"}', '{"message":"expired"}', false,
   :'base'::timestamptz + interval '25 days 30.654321 seconds'),
  ('HIST-3', 2000, 'comment.created', '{"kind":"session","id":"session-1"}', '{"message":"in the margin"}', false,
   :'base'::timestamptz + interval '25 days 6 minutes 30.654321 seconds');

INSERT INTO handoffs (issue_key, phase, version, body, author, created_at)
SELECT 'HIST-' || (n % 50 + 1), 'plan', n / 50 + 1, '{"summary":"handoff ' || n || '"}', '{"kind":"session","id":"session-1"}',
       :'base'::timestamptz + n * interval '71 minutes 3.5 seconds'
FROM generate_series(0, 599) n;

-- HIST's field changes before day 19, as the intake wrote them. The rest of the daemons' field
-- changes, the whole reads and the intake's transactions after it are written by the acceptance
-- (seedLegion), each in a transaction of its own, as Dispatch writes them: a whole read's rows and
-- its legion_reads row share their transaction, which is how the copy finds them.
INSERT INTO legion_observations (project, issue_key, field, value, observed_at)
SELECT 'HIST', CASE WHEN n % 10 = 0 THEN '' ELSE 'HIST-' || (n % 50 + 1) END, 'phase', to_jsonb('phase-' || n), at
FROM (SELECT n, :'base'::timestamptz + n * interval '14 minutes 23.333333 seconds' AS at FROM generate_series(0, 2999) n) series
WHERE at < :'base'::timestamptz + interval '19 days'
ORDER BY at;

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

-- Rows written before their cut that change after it. The step, run and plan tables are cut 10
-- minutes after the later of two times: Dispatch announced, at noon on day 27, that every live
-- process serves a build whose emits lists step.recorded and plan.recorded, and published that
-- announcement an hour later, so the cut is 13:10; Dispatch announced a next such build at 20:00;
-- the rollback announced at midnight on day 28 opens a window at that announcement before it less
-- the margin, 19:50, until the next such announcement, at noon on day 28, closes it at 12:10. The Dispatch lanes'
-- cut is about 25 days 12 minutes in.
-- - A step node made on the first day gains a rating on day 29, after the window closed, as a value
--   tuple records.
-- - A run made on day 2 ends on day 26, before the build cut, so its end is history and the bus
--   carries none of it.
-- - HIST-1's plan, version 1 when it is made, is written again as version 2 six hours into day 25,
--   before the build cut, with a summary whose text is a quoted string, and as version 3 on day 29,
--   after the window closed; every write states every attribute again.
-- - The step whose step.recorded is the first stored is made a second before it, on day 27.
-- - A step made at six on day 27 is an old process's write during the roll: after that first
--   step.recorded and before the announcement, so no event carries it.
-- - A step made at 12:40 on day 27 is after the announcement and before Dispatch published it, so
--   no stored event carries it, and a cut at the announcement alone would lose it: no window
--   covers it.
-- - A step made at ten in the evening of day 27 is an old process's write during the roll back:
--   after the next build's announcement and before the rollback's own, so no event carries it.
-- - A step made at six on day 28 is inside the rollback's window, and no event carries it either.
-- - An event of day 24 is published on day 26, after the dispatch cut, and one of day 1 the second
--   after it is made.
UPDATE workflow_nodes SET attributes = attributes || '{"rating":"good"}' WHERE kind = 'step' AND id = 'HIST-1/run-0';
INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
VALUES ('step', 'HIST-1/run-0', 'rating', 'value', 'good', :'base'::timestamptz + interval '29 days', '{"kind":"session","id":"daemon"}', 0);
INSERT INTO workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
VALUES ('step', 'HIST-2/late-end', 'step', 'public', 'live',
        '{"issue":"HIST-2","project":"HIST","role":"implementer","result":"passed","ended_at":"2026-11-27T00:00:00Z"}',
        :'base'::timestamptz + interval '2 days', '{"kind":"session","id":"daemon"}', 0);
INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
SELECT 'step', 'HIST-2/late-end', kind, to_kind, to_id, at, '{"kind":"session","id":"daemon"}', 0
FROM (VALUES
  ('part_of', 'issue', 'HIST-2', :'base'::timestamptz + interval '2 days'),
  ('issue', 'value', 'HIST-2', :'base'::timestamptz + interval '2 days'),
  ('project', 'value', 'HIST', :'base'::timestamptz + interval '2 days'),
  ('role', 'value', 'implementer', :'base'::timestamptz + interval '2 days'),
  ('result', 'value', 'passed', :'base'::timestamptz + interval '26 days'),
  ('ended_at', 'value', '2026-11-27T00:00:00Z', :'base'::timestamptz + interval '26 days')
) AS run(kind, to_kind, to_id, at);
INSERT INTO workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
VALUES ('step', 'HIST-4/overlap', 'step', 'public', 'live', '{"issue":"HIST-4","project":"HIST","role":"tester"}',
        :'base'::timestamptz + interval '26 days 23 hours 59 minutes 59 seconds', '{"kind":"session","id":"daemon"}', 0);
INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
VALUES ('step', 'HIST-4/overlap', 'part_of', 'issue', 'HIST-4', :'base'::timestamptz + interval '26 days 23 hours 59 minutes 59 seconds',
        '{"kind":"session","id":"daemon"}', 0);
INSERT INTO workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
VALUES ('step', 'HIST-6/rolling', 'step', 'public', 'live', '{"issue":"HIST-6","project":"HIST","role":"implementer"}',
        :'base'::timestamptz + interval '27 days 6 hours', '{"kind":"session","id":"daemon"}', 0),
       ('step', 'HIST-9/published-late', 'step', 'public', 'live', '{"issue":"HIST-9","project":"HIST","role":"implementer"}',
        :'base'::timestamptz + interval '27 days 12 hours 40 minutes', '{"kind":"session","id":"daemon"}', 0),
       ('step', 'HIST-8/rolling-back', 'step', 'public', 'live', '{"issue":"HIST-8","project":"HIST","role":"implementer"}',
        :'base'::timestamptz + interval '27 days 22 hours', '{"kind":"session","id":"daemon"}', 0),
       ('step', 'HIST-7/rolled-back', 'step', 'public', 'live', '{"issue":"HIST-7","project":"HIST","role":"implementer"}',
        :'base'::timestamptz + interval '28 days 6 hours', '{"kind":"session","id":"daemon"}', 0);
INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
VALUES ('step', 'HIST-6/rolling', 'part_of', 'issue', 'HIST-6', :'base'::timestamptz + interval '27 days 6 hours',
        '{"kind":"session","id":"daemon"}', 0),
       ('step', 'HIST-9/published-late', 'part_of', 'issue', 'HIST-9', :'base'::timestamptz + interval '27 days 12 hours 40 minutes',
        '{"kind":"session","id":"daemon"}', 0),
       ('step', 'HIST-8/rolling-back', 'part_of', 'issue', 'HIST-8', :'base'::timestamptz + interval '27 days 22 hours',
        '{"kind":"session","id":"daemon"}', 0),
       ('step', 'HIST-7/rolled-back', 'part_of', 'issue', 'HIST-7', :'base'::timestamptz + interval '28 days 6 hours',
        '{"kind":"session","id":"daemon"}', 0);
UPDATE workflow_nodes SET attributes = '{"issue":"HIST-1","project":"HIST","version":3,"source":"owner","tasks":["t1","t2","t3"],"summary":"final"}'
WHERE kind = 'plan' AND id = 'HIST-1/plan';
INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
SELECT 'plan', 'HIST-1/plan', attribute, 'value', value, at, '{"kind":"session","id":"daemon"}', 0
FROM (VALUES
  ('issue', 'HIST-1', :'base'::timestamptz + interval '1 day 9 hours'),
  ('project', 'HIST', :'base'::timestamptz + interval '1 day 9 hours'),
  ('version', '1', :'base'::timestamptz + interval '1 day 9 hours'),
  ('source', 'default', :'base'::timestamptz + interval '1 day 9 hours'),
  ('tasks', '["t1"]', :'base'::timestamptz + interval '1 day 9 hours'),
  ('summary', 'first', :'base'::timestamptz + interval '1 day 9 hours'),
  ('issue', 'HIST-1', :'base'::timestamptz + interval '25 days 6 hours'),
  ('project', 'HIST', :'base'::timestamptz + interval '25 days 6 hours'),
  ('version', '2', :'base'::timestamptz + interval '25 days 6 hours'),
  ('source', 'owner', :'base'::timestamptz + interval '25 days 6 hours'),
  ('tasks', '["t1","t2"]', :'base'::timestamptz + interval '25 days 6 hours'),
  ('summary', '"draft"', :'base'::timestamptz + interval '25 days 6 hours'),
  ('issue', 'HIST-1', :'base'::timestamptz + interval '29 days'),
  ('project', 'HIST', :'base'::timestamptz + interval '29 days'),
  ('version', '3', :'base'::timestamptz + interval '29 days'),
  ('source', 'owner', :'base'::timestamptz + interval '29 days'),
  ('tasks', '["t1","t2","t3"]', :'base'::timestamptz + interval '29 days'),
  ('summary', 'final', :'base'::timestamptz + interval '29 days')
) AS plan(attribute, value, at);
INSERT INTO events (issue_key, seq, type, actor, payload, notify, created_at, published_at) VALUES
  ('HIST-3', 1000, 'comment.created', '{"kind":"session","id":"session-1"}', '{"published":"later"}', true,
   :'base'::timestamptz + interval '24 days', :'base'::timestamptz + interval '26 days'),
  ('HIST-3', 1001, 'comment.created', '{"kind":"session","id":"session-1"}', '{"published":"at once"}', true,
   :'base'::timestamptz + interval '1 day', :'base'::timestamptz + interval '1 day 1 second');

-- Pull requests and the issues they are credited to, copied as Dispatch holds them: one stored
-- row per source row, keyed by the repository GitHub spelled and the number. Which issue a pull
-- request belongs to is the store's view events.pull_request_issue, over those rows and the
-- attribution events published after the copy, and these rows hold a case of each part of it.
-- - acme/widgets#1: a head row credited to HIST-1 that never moved, and a merged population row of
--   the other spelling credited to HIST-9, written at the seed's own clock: the head row decides,
--   however late the population row was written.
-- - acme/widgets#2: a head row credited to nobody. acme/gadgets#3: a head row credited to HIST-2,
--   whose credit moves to HIST-6 between two runs of the copy.
-- - acme/widgets#4: a merged population row no head row holds, credited to HIST-3, which an
--   attribution event moves after the copy.
-- - acme/tools#5: two head rows, Acme/Tools credited to HIST-4 and moved on day 12, acme/tools
--   credited to HIST-5 and moved on day 10, with a population row spelled acme/tools. Dispatch
--   follows acme/tools, and the newest move is of the row it does not follow, so the pull request
--   belongs to HIST-4.
-- - acme/gears#9: two head rows that never moved, with no population row: the first by repository
--   in byte order, Acme/Gears, decides, HIST-10.
-- - acme/parts#7: two head rows that never moved, with a population row spelled acme/parts: that
--   spelling decides over byte order, HIST-13.
INSERT INTO pull_request_heads (repo, number, head_sha, state, issue_key, url, event_at) VALUES
  ('Acme/Widgets', 1, 'sha-1', 'merged', 'HIST-1', 'https://github.com/Acme/Widgets/pull/1', NULL),
  ('acme/widgets', 2, 'sha-2', 'merged', NULL, 'https://github.com/acme/widgets/pull/2', NULL),
  ('acme/gadgets', 3, 'sha-3', 'open', 'HIST-2', 'https://github.com/acme/gadgets/pull/3', NULL),
  ('Acme/Tools', 5, 'sha-5a', 'merged', 'HIST-4', 'https://github.com/Acme/Tools/pull/5', :'base'::timestamptz + interval '12 days'),
  ('acme/tools', 5, 'sha-5b', 'merged', 'HIST-5', 'https://github.com/acme/tools/pull/5', :'base'::timestamptz + interval '10 days'),
  ('Acme/Parts', 7, 'sha-7a', 'merged', 'HIST-12', 'https://github.com/Acme/Parts/pull/7', NULL),
  ('acme/parts', 7, 'sha-7b', 'merged', 'HIST-13', 'https://github.com/acme/parts/pull/7', NULL),
  ('Acme/Gears', 9, 'sha-9a', 'merged', 'HIST-10', 'https://github.com/Acme/Gears/pull/9', NULL),
  ('acme/gears', 9, 'sha-9b', 'merged', 'HIST-11', 'https://github.com/acme/gears/pull/9', NULL);
INSERT INTO delivery_pull_requests (repo, number, title, url, author, issue_key) VALUES
  ('acme/widgets', 1, 'HIST-9 widgets', 'https://github.com/acme/widgets/pull/1', 'p', 'HIST-9'),
  ('acme/widgets', 4, 'HIST-3 widgets', 'https://github.com/acme/widgets/pull/4', 'p', 'HIST-3'),
  ('acme/parts', 7, 'HIST-14 parts', 'https://github.com/acme/parts/pull/7', 'p', 'HIST-14'),
  ('acme/tools', 5, 'HIST-8 tools', 'https://github.com/acme/tools/pull/5', 'p', 'HIST-8');
