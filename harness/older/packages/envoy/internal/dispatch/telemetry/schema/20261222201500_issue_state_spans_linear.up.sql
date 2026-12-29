-- events.issue_state_spans and events.issue_intervals, as 20261222150106_design_gate_stepless
-- (issue_state_spans) and 20261222150341_check_attempts (issue_intervals) write them, work out each
-- issue's rows with lambdas that read a whole array of the issue at each element of another:
-- ClickHouse copies the array they read once for each element (the lambda's captured column), so
-- their memory grew with the square of the issue's state changes. On 2026-12-22 from 19:55Z
-- production's refresh of events.issue_timeline_rows failed every 30 seconds at its definer's
-- 2,000,000,000 bytes (Code 241, in issue_state_spans' arrayExists over the starts): LINUX-3996
-- holds 7,825 claim changes, and its mark could not pass that issue, so no issue's stored timeline
-- moved. Both views now compute each issue's rows in memory that grows with its changes, and give
-- the same rows as those migrations' views (INFRA-979):
--   - issue_state_spans finds each start's own end by sorting the issue's starts by field, end
--     role, step and place, so the start that ends it is its neighbour, rather than by searching
--     every later start; a design gate's other end (the next designGate change that names no step,
--     or the next move of the phase to done) by filling those starts' times backwards over the
--     starts; and carries the phase and its step's role forward over the phase changes (arrayFill)
--     rather than searching every earlier change.
--   - issue_intervals takes each moment's claim state from one sort of the claim states and the
--     moments together, rather than by searching every claim state at each moment, and pairs each
--     cut, mid and label with its neighbour by shifting the array, rather than by indexing an array
--     inside a lambda. Its sources are as 20261222150341_check_attempts reads them.
-- events.issue_state_spans_public and events.issue_intervals_public read these views (SELECT *)
-- and are unchanged.
--
-- Every statement can run again over what it made: CREATE OR REPLACE VIEW.
CREATE OR REPLACE VIEW events.issue_state_spans
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, s.1 AS field, s.2 AS role, s.3 AS step, s.4 AS value, s.5 AS started_at, s.6 AS ended_at
FROM (
    SELECT project, issue_key,
        -- Each start's own end: the next start's at where that one has the same field, end role and
        -- step, found by sorting the starts by (field, end role, step, place in starts), where that
        -- start is the neighbour, and put back in the order of the starts.
        arraySort((i, x) -> (x.1, x.6, x.3, i), arrayEnumerate(starts), starts) AS places,
        arraySort((x, i) -> (x.1, x.6, x.3, i), starts, arrayEnumerate(starts)) AS grouped,
        arraySort((e, i) -> i,
            arrayMap((x, n) -> if(n.1 = x.1 AND n.6 = x.6 AND n.3 = x.3, toNullable(n.5), NULL), grouped, arrayShiftLeft(grouped, 1)),
            places) AS own_ends,
        -- A design gate's other end: the at of the next start, after each start, that is a
        -- designGate change naming no step or a move of the phase to done (filled backwards).
        arrayShiftLeft(arrayReverseFill(e -> e IS NOT NULL,
            arrayMap(y -> if((y.1 = 'designGate' AND y.3 = '') OR (y.1 = 'phase' AND y.4 = 'done'), toNullable(y.5), NULL), starts)), 1) AS gate_ends,
        -- Each span ends at its own end, and a design gate's at the earlier of that and its other end.
        arrayMap((x, own, gate) -> (x.1, x.2, x.3, x.4, x.5,
                if(x.1 = 'designGate' AND gate IS NOT NULL AND (own IS NULL OR gate < own), gate, own)),
            starts, own_ends, gate_ends) AS spans
    FROM (
        SELECT project, issue_key,
            arraySort(x -> x.7, arrayConcat(
                -- A phase start at each phase or stepRole change that changes the phase or its
                -- step's role, and at the first.
                arrayFilter((x, changed) -> changed,
                    arrayMap((m, p) -> ('phase',
                            multiIf(p.1 = 'step', p.2, p.1 IN ('admitted', 'accepting'), 'architect',
                                p.1 = 'planning', 'planner', p.1 IN ('implementing', 'retro'), 'implementer',
                                p.1 = 'testing', 'tester', p.1 = 'reviewing', 'reviewer', p.1 = 'merging', 'merger', ''),
                            '', if(p.1 = '', 'none', p.1), m.1, '', (m.1, m.2, m.3, m.4)),
                        moves, phases),
                    arrayMap((p, previous, k) -> k = 1 OR p != previous, phases, arrayShiftRight(phases, 1), arrayEnumerate(phases))),
                arrayMap(c -> ('slot', '', '', if(c.8 = 'null', 'none', 'held'), c.1, '', (c.1, c.2, c.3, c.4)),
                    arrayFilter(c -> c.5 = 'slot', changes)),
                arrayMap(c -> ('claim', c.6, '', if(c.9 = '', 'none', c.9), c.1, c.6, (c.1, c.2, c.3, c.4)),
                    arrayFilter(c -> c.5 = 'claim', changes)),
                arrayMap(c -> ('designGate', '', c.7, if(c.9 = '', 'none', c.9), c.1, '', (c.1, c.2, c.3, c.4)),
                    arrayFilter(c -> c.5 = 'designGate', changes)),
                arrayMap(c -> ('waitingOn', '', '', if(c.8 = 'null', 'none', JSONExtractString(c.8, 'kind')), c.1, '', (c.1, c.2, c.3, c.4)),
                    arrayFilter(c -> c.5 = 'waitingOn', changes)))) AS starts
        FROM (
            SELECT project, issue_key, changes, moves,
                -- The phase and its step's role after each phase or stepRole change: the last
                -- phase change's value carried forward, '' before the first, and where that is
                -- step, the last stepRole change's.
                arrayMap((p, r) -> (p, if(p = 'step', r, '')),
                    arrayFill((v, c) -> c.5 = 'phase', arrayMap(c -> if(c.5 = 'phase', c.9, ''), moves), moves),
                    arrayFill((v, c) -> c.5 = 'stepRole', arrayMap(c -> if(c.5 = 'stepRole', c.9, ''), moves), moves)) AS phases
            FROM (
                SELECT project, issue_key,
                    arraySort(c -> (c.1, c.2, c.3, c.4), groupArray(CAST((at, state_id, seq, place, field, role, step, new_raw, new_text)
                        AS Tuple(DateTime64(3, 'UTC'), String, UInt64, UInt32, String, String, String, String, String)))) AS changes,
                    arrayFilter(c -> c.5 IN ('phase', 'stepRole'), changes) AS moves
                FROM (
                    SELECT project, issue_key, at, state_id, seq, place,
                        JSONExtractString(change, 'field') AS field,
                        JSONExtractString(change, 'role') AS role,
                        JSONExtractString(change, 'step') AS step,
                        JSONExtractRaw(change, 'new') AS new_raw,
                        if(JSONType(change, 'new') = 'String', JSONExtractString(change, 'new'), '') AS new_text
                    FROM events.legion_state_events FINAL
                    ARRAY JOIN JSONExtractArrayRaw(event, 'changes') AS change, arrayEnumerate(JSONExtractArrayRaw(event, 'changes')) AS place
                    WHERE kind = 'change' AND issue_key != ''
                )
                GROUP BY project, issue_key
            )
        )
    )
)
ARRAY JOIN spans AS s
WHERE s.4 != 'none' AND (s.6 IS NULL OR s.6 > s.5);

CREATE OR REPLACE VIEW events.issue_intervals
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(3, 'UTC') AS as_of,
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end,
    'Tuple(from_at DateTime64(3, \'UTC\'), to_at DateTime64(3, \'UTC\'), rank UInt8, kind String, segment String, person String, ref String, detail String)' AS claim_row,
    'Tuple(from_at DateTime64(3, \'UTC\'), to_at DateTime64(3, \'UTC\'))' AS span_row,
    'Tuple(role String, state String, started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')))' AS state_row,
    'Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')), value String, role String)' AS phase_row,
    'Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')), step String)' AS gate_row,
    'Tuple(kind String, segment String, state String, person String, detail String, ref String)' AS label_row
SELECT project, issue_key, issue_type, toUInt32(k) AS position,
    piece_from AS from_at, piece_to AS to_at,
    dateDiff('millisecond', piece_from, piece_to) / 60000 AS minutes,
    piece_label.kind AS kind, piece_label.segment AS segment, piece_label.state AS state, piece_label.person AS person,
    piece_label.detail AS detail, piece_label.ref AS ref, NOT done AND k = pieces AS open
FROM (
    SELECT project, issue_key, issue_type, done, labels, pieces_from, pieces_to, length(labels) AS pieces
    FROM (
        SELECT project, issue_key, issue_type, done,
            arraySort(arrayDistinct(arrayConcat([t0, t1], arrayFilter(t -> t > t0 AND t < t1, arrayConcat(
                arrayMap(c -> c.from_at, claims), arrayMap(c -> c.to_at, claims),
                arrayMap(c -> c.started_at, claim_states), arrayMap(c -> ifNull(c.ended_at, t1), claim_states)))))) AS cuts,
            -- The middle of each piece between two neighbouring cuts.
            arrayMap((a, b) -> fromUnixTimestamp64Milli(intDiv(toUnixTimestamp64Milli(a) + toUnixTimestamp64Milli(b), 2), 'UTC'),
                arrayPopBack(cuts), arrayPopFront(cuts)) AS mids,
            -- The claims that cover each moment, the first in the order above first; of claims of
            -- one rank that start at once (two asks opened in one instant), the least ref, person,
            -- segment and detail first, so every read of the issue names the same one.
            arrayMap(m -> arraySort(c -> (c.rank, c.from_at, c.ref, c.person, c.segment, c.detail),
                arrayFilter(c -> c.from_at <= m AND c.to_at > m, claims)), mids) AS covering,
            -- The role's claim state at each moment a stage visit covers, '' where none: the claim
            -- states and the moments sorted together by role and time (a state before a moment of
            -- its instant), each moment taking the last state before it, which holds the moment if
            -- it is of the moment's role and has not ended. A role's claim states do not overlap
            -- (events.issue_state_spans), so that is the one state that can hold it.
            arraySort(e -> (e.1, e.2, e.3), arrayConcat(
                arrayMap(s -> (s.role, s.started_at, 0, s.state, ifNull(s.ended_at, as_of), 0), claim_states),
                arrayMap((cv, m, j) -> (if(notEmpty(cv) AND cv[1].kind = 'stage', cv[1].segment, ''), m, 1, '', m, j),
                    covering, mids, arrayEnumerate(mids)))) AS sweep,
            arrayMap(x -> x.2, arraySort(x -> x.1, arrayFilter(x -> x.1 > 0,
                arrayMap((e, held) -> (e.6, if(held.3 = 0 AND held.1 = e.1 AND held.5 > e.2, held.4, '')),
                    sweep, arrayFill(e -> e.3 = 0, sweep))))) AS stage_states,
            arrayMap((cv, m, stage_state) -> if(notEmpty(cv),
                    CAST((cv[1].kind, cv[1].segment, if(cv[1].kind = 'stage', stage_state, ''), cv[1].person, cv[1].detail, cv[1].ref), label_row),
                    CAST(('wait',
                        multiIf(empty(visit_spans), 'no stage',
                            NOT arrayExists(v -> v.to_at <= m, visit_spans), 'before first stage',
                            NOT arrayExists(v -> v.from_at > m, visit_spans), if(done, 'to done', 'after last stage'),
                            arrayExists(t -> t > arrayMax(arrayMap(v -> v.to_at, arrayFilter(v -> v.to_at <= m, visit_spans)))
                                AND t <= arrayMin(arrayMap(v -> v.from_at, arrayFilter(v -> v.from_at > m, visit_spans))), merges), 'merge',
                            'handover'),
                        '', '', '', ''), label_row)), covering, mids, stage_states) AS raw_labels,
            -- A piece starts where its label differs from the piece's before it; it runs to the
            -- next piece's start, the last to the last cut.
            arrayMap((label, previous, j) -> j = 1 OR label != previous, raw_labels, arrayShiftRight(raw_labels, 1), arrayEnumerate(raw_labels)) AS firsts,
            arrayFilter((cut, first) -> first, arrayPopBack(cuts), firsts) AS pieces_from,
            if(empty(pieces_from), pieces_from, arrayPushBack(arrayPopFront(pieces_from), cuts[-1])) AS pieces_to,
            arrayFilter((label, first) -> first, raw_labels, firsts) AS labels
        FROM (
            SELECT project, issue_key,
                anyIf(issue_type, part = 'life') AS issue_type,
                anyIf(filed_at, part = 'life') AS t0,
                anyIf(done_at, part = 'life') AS done_at,
                ifNull(done_at, as_of) AS t1,
                done_at IS NOT NULL AS done,
                groupArrayArray(part_claims) AS claims,
                groupArrayArray(part_spans) AS visit_spans,
                groupArrayArray(part_merges) AS merges,
                groupArrayArray(part_states) AS claim_states
            FROM (
                -- The issue's life: its statuses before work is ready or after done, and its blocks.
                SELECT project, issue_key, 'life' AS part, issue_type, filed_at, done_at,
                    arrayConcat(
                        arrayMap(j -> CAST((status_at[j], if(j < length(status_at), status_at[j + 1], no_end),
                                5, 'wait', if(status_to[j] = 'done', 'done', 'not ready'), '', 'status', status_to[j]), claim_row),
                            arrayFilter(j -> status_to[j] IN ('triage', 'icebox', 'backlog', 'done'), arrayEnumerate(status_at))),
                        arrayMap(j -> CAST((blocked_at[j], if(j < length(blocked_at), blocked_at[j + 1], no_end),
                                6, 'wait', 'blocked by another issue', '', 'blocked_by', arrayStringConcat(blocked_by[j], ' ')), claim_row),
                            arrayFilter(j -> notEmpty(blocked_by[j]), arrayEnumerate(blocked_at))),
                        arrayMap(h -> CAST((h.1, h.2, 0, 'unknown', 'unknown', '', concat('unknown/', h.3), h.3), claim_row), holes)) AS part_claims,
                    CAST([], concat('Array(', span_row, ')')) AS part_spans,
                    CAST([] AS Array(DateTime64(3, 'UTC'))) AS part_merges,
                    CAST([], concat('Array(', state_row, ')')) AS part_states
                FROM events.issue_lives
                LEFT JOIN (
                    SELECT project, groupArray((from_at, until_at, cause)) AS holes
                    FROM events.state_unknown_intervals FINAL
                    WHERE until_at > from_at
                    GROUP BY project
                ) AS u USING (project)
                UNION ALL
                -- The issue's stage visits that have a start, but its check runs.
                SELECT project, issue_key, 'visits', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    groupArrayIf(CAST((assumeNotNull(started_at), ifNull(ended_at, no_end), 1, 'stage', stage, '', vid, toString(visit)), claim_row),
                        started_at IS NOT NULL),
                    groupArrayIf(CAST((ifNull(started_at, assumeNotNull(ended_at)), ifNull(ended_at, no_end)), span_row),
                        started_at IS NOT NULL OR ended_at IS NOT NULL),
                    [], []
                FROM events.stage_visits
                WHERE NOT startsWith(vid, 'check/')
                GROUP BY project, issue_key
                UNION ALL
                -- The daemon's state: the phases no role works, closed design gates, and a worked phase's
                -- wait for a new session (a slot held) or for a slot, and each role's claim states.
                SELECT project, issue_key, 'state', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    arrayConcat(
                        arrayMap(p -> CAST((p.started_at, ifNull(p.ended_at, no_end), 3, 'wait',
                                if(p.value = 'awaiting_person', 'on a person', p.value), '', concat('phase/', p.value), ''), claim_row),
                            arrayFilter(p -> p.value IN ('awaiting_person', 'awaiting_children', 'held', 'verifying'), phases)),
                        arrayMap(g -> CAST((g.started_at, ifNull(g.ended_at, no_end), 4, 'wait', 'design gate', '', if(g.step = '', 'gate', concat('gate/', g.step)), g.step), claim_row),
                            gates),
                        arrayFlatten(arrayMap(p -> arrayMap(s -> CAST((greatest(p.started_at, s.started_at), least(ifNull(p.ended_at, no_end), ifNull(s.ended_at, no_end)),
                                    7, 'wait', 'new session', '', concat('phase/', p.value), p.role), claim_row),
                                arrayFilter(s -> s.started_at < ifNull(p.ended_at, no_end) AND ifNull(s.ended_at, no_end) > p.started_at, slots)),
                            arrayFilter(p -> p.role != '', phases))),
                        arrayMap(p -> CAST((p.started_at, ifNull(p.ended_at, no_end), 8, 'wait',
                                if(empty(slots), 'waiting to start', 'slot'), '', concat('phase/', p.value), p.role), claim_row),
                            arrayFilter(p -> p.role != '', phases))),
                    [], [], claim_states
                FROM (
                    SELECT project, issue_key,
                        groupArrayIf(CAST((started_at, ended_at, value, role), phase_row), field = 'phase') AS phases,
                        groupArrayIf(CAST((started_at, ended_at), concat('Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')))')),
                            field = 'slot') AS slots,
                        groupArrayIf(CAST((started_at, ended_at, step), gate_row), field = 'designGate' AND value = 'closed') AS gates,
                        groupArrayIf(CAST((role, value, started_at, ended_at), state_row), field = 'claim') AS claim_states
                    FROM events.issue_state_spans
                    GROUP BY project, issue_key
                )
                UNION ALL
                -- The issue's open asks, each on its person.
                SELECT project, issue_key, 'asks', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    groupArray(CAST((from_at, ifNull(to_at, no_end), 2, 'wait', 'on a person', person, concat('ask/', ask_id), ask_kind), claim_row)),
                    [], [], []
                FROM events.person_waits
                GROUP BY project, issue_key
                UNION ALL
                -- The issue's credited pull requests: their merges, stays in the queue and waits for the code owner.
                SELECT project, issue_key, 'pulls', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    arrayConcat(
                        arrayFlatten(groupArray(arrayMap(s -> CAST((s.1, ifNull(s.2, no_end), 9, 'wait', 'merge queue', '',
                                concat('pr/', repo, '#', toString(number)), ''), claim_row),
                            queue_stays))),
                        groupArrayIf(CAST((assumeNotNull(reviewed_at), ifNull(approved_at, no_end), 10, 'wait',
                                'code owner approval', '', concat('pr/', repo, '#', toString(number)), ''), claim_row),
                            reviewed_at IS NOT NULL AND (approved_at IS NOT NULL OR awaiting_approval_since IS NOT NULL))),
                    [], groupArrayIf(assumeNotNull(merged_at), merged_at IS NOT NULL), []
                FROM events.issue_pull_requests
                GROUP BY project, issue_key
            )
            GROUP BY project, issue_key
            HAVING countIf(part = 'life') > 0
        )
    )
)
ARRAY JOIN labels AS piece_label, pieces_from AS piece_from, pieces_to AS piece_to, arrayEnumerate(labels) AS k;
