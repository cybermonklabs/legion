-- The workflow version of each stage visit (LINUX-2194 R16's "The workflow version"; R18's
-- figures and flags, R22's filter and R29's map are each per stage and workflow version): the
-- commit of the role files that governed the visit, read from the visit's own records, never
-- guessed. REFERENCE.md says what each column holds.
--
-- A farm stage's `Stage started: <stage> <launch>` comment carries the commit its launcher rendered
-- the stage's role file from on a line `Role files: <commit>`, and the worker's resolved base for
-- the issue-type files on a line `Base: <commit>`; events.issue_facts keeps such a comment's whole
-- body. The version is both commits: a visit that such a comment starts reads role_files where the
-- comment gives both, and missing otherwise, with the reason naming each line that is absent or
-- empty, while it still gives whichever commit the comment does name. The body is the one the
-- comment was created with: an edit of the comment changes nothing here (events.issue_facts keeps
-- comment.created's body alone). A Legion daemon records no role-file commit for its steps
-- (step.recorded, the state and worker lanes name none), and Legion's store holds no list of the
-- commits that changed the role files on the default branch, so a visit a step record, a phase or
-- a hand-off starts reads missing, with that reason, never a version guessed from the time.
--
-- The view reads each issue's visits from its stored row (events.issue_timeline_rows), as the
-- window views of 20261222030000_issue_timeline do, so a read of a project's every visit reads one
-- row an issue and no live view; the visits are as far behind the issue's newest change as that
-- migration's refresh says. It combines that row and the issue's `Stage started` comments by
-- UNION ALL and GROUP BY project, issue_key, so a reader's filter on project and issue_key reaches
-- both reads, each by its table's sort key.
--
-- Every statement can run again over what it made: CREATE OR REPLACE VIEW and GRANT.
CREATE OR REPLACE VIEW events.stage_visit_versions
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    'Tuple(stage String, visit UInt16, vid String, started_at Nullable(DateTime64(3, \'UTC\')), start_record String)' AS visit_row,
    'Tuple(vid String, has_role_line Bool, has_base_line Bool, role_files String, base String)' AS start_row
SELECT * EXCEPT (s, role_gap, base_gap) FROM (
    SELECT project, issue_key, v.stage AS stage, v.visit AS visit, v.vid AS vid, v.started_at AS started_at,
        v.start_record AS start_record,
        -- The `Stage started` comment that starts the visit; the empty tuple for a visit no such
        -- comment starts.
        arrayFirst(c -> c.vid = v.vid, starts) AS s,
        if(s.vid = '', '', s.role_files) AS workflow_version,
        if(s.vid = '', '', s.base) AS base,
        multiIf(NOT s.has_role_line, 'no Role files line', s.role_files = '', 'an empty Role files line', '') AS role_gap,
        multiIf(NOT s.has_base_line, 'no Base line', s.base = '', 'an empty Base line', '') AS base_gap,
        toLowCardinality(if(s.vid != '' AND role_gap = '' AND base_gap = '', 'role_files', 'missing')) AS version_source,
        multiIf(s.vid = '', 'no record of the visit names the role files',
            version_source = 'role_files', '',
            concat('its Stage started comment has ', arrayStringConcat(arrayFilter(g -> g != '', [role_gap, base_gap]), ' and '))) AS missing_reason
    FROM (
        SELECT project, issue_key, groupArrayArray(visits) AS visits, groupArrayArray(starts) AS starts
        FROM (
            SELECT project, issue_key,
                arrayMap(x -> CAST((x.stage, x.visit, x.vid, x.started_at, x.start_record), visit_row), visits) AS visits,
                CAST([], concat('Array(', start_row, ')')) AS starts
            FROM events.issue_timeline_rows FINAL
            UNION ALL
            SELECT project, issue_key,
                CAST([], concat('Array(', visit_row, ')')),
                groupArray(CAST((concat('comment/', record_id), match(body, '(?m)^Role files:'), match(body, '(?m)^Base:'),
                    extract(body, '(?m)^Role files:[ \\t]*(\\S*)'), extract(body, '(?m)^Base:[ \\t]*(\\S*)')), start_row))
            FROM events.issue_facts FINAL
            WHERE issue_key != '' AND type = 'comment.created' AND startsWith(body, 'Stage started: ')
            GROUP BY project, issue_key
        )
        GROUP BY project, issue_key
    )
    ARRAY JOIN visits AS v
);

-- The view legion_reader reads: the rows of projects marked public (events.public_projects).
CREATE OR REPLACE VIEW events.stage_visit_versions_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.stage_visit_versions
WHERE project IN (SELECT project_key FROM events.public_projects);

-- legion_dispatch_reader reads both views, legion_reader the public one alone
-- (20261217065554_events_store says why each statement runs ON CLUSTER events).
GRANT ON CLUSTER events SELECT ON events.stage_visit_versions, SELECT ON events.stage_visit_versions_public TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.stage_visit_versions_public TO legion_reader;
