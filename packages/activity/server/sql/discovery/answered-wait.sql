SELECT w.ask_id AS episode_key, concat(w.issue_key, ': answer and open wait') AS title,
  'Dispatch has an answer receipt, but the wait view still lists this ask as open. The views can arrive at different times; this does not establish that the asker is still waiting.' AS reason,
  a.answered_at AS occurred_at, concat(w.issue_key, '/ask/',w.ask_id) AS evidence
FROM events.person_waits_public AS w
INNER JOIN (SELECT JSONExtractString(payload,'id') AS id, max(issued_at) AS answered_at
  FROM events.dispatch_events_public WHERE issued_at >= {from:DateTime64(3)} AND issued_at < {to:DateTime64(3)} AND type='ask.answered' AND issue_key != ''
  GROUP BY id) AS a ON w.ask_id=a.id
WHERE w.open=1 AND w.from_at >= {from:DateTime64(3)} AND w.from_at < {to:DateTime64(3)}
  AND a.answered_at < {to:DateTime64(3)} - INTERVAL 30 MINUTE
ORDER BY a.answered_at DESC,w.ask_id LIMIT 5
