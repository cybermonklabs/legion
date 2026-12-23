SELECT s.session_id AS episode_key, 'Long session with no matching issue record' AS title,
  concat('The transcript spans ', toString(dateDiff('minute', s.started_at,s.ended_at)),
  ' minutes. No matching recent stage or claim record, or issue key in the title, was found. This does not prove that the session had no issue.') AS reason,
  s.ended_at AS occurred_at, concat('agent/',s.session_id) AS evidence
FROM transcripts.sessions_latest AS s
WHERE s.ended_at >= {from:DateTime64(3)} AND s.ended_at < {to:DateTime64(3)}
  AND s.started_at >= {from:DateTime64(3)} AND s.started_at < {to:DateTime64(3)}
  AND dateDiff('minute',s.started_at,s.ended_at) >= 180 AND s.n_lines >= 500
  AND match(s.session_id,'^[0-9a-f-]{36}$') AND NOT match(ifNull(s.title,''),'[A-Z][A-Z0-9]+-[0-9]+')
  AND s.session_id NOT IN (SELECT arrayJoin(arrayDistinct(arrayPushBack(sessions, session)))
    FROM events.stage_visits_public WHERE (started_at >= {from:DateTime64(3)} AND started_at < {to:DateTime64(3)})
      OR (ended_at >= {from:DateTime64(3)} AND ended_at < {to:DateTime64(3)}))
  AND s.session_id NOT IN (SELECT actor_id FROM events.dispatch_events_public
    WHERE issued_at >= {from:DateTime64(3)} AND issued_at < {to:DateTime64(3)} AND type='issue.claimed' AND actor_kind='session')
ORDER BY dateDiff('minute', s.started_at,s.ended_at) DESC, s.session_id LIMIT 5
