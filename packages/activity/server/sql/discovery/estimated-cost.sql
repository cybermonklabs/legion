SELECT concat(host,'/',session_id, ':', toString(hour)) AS episode_key,
  'Hourly transcript cost estimate increased' AS title,
  concat('Estimated $',toString(round(estimate,2)),' in one UTC hour versus $',toString(round(previous,2)),
    ' in the preceding hour. This is a transcript estimate, not a bill.') AS reason,
  last_usage AS occurred_at, concat('agent/',session_id) AS evidence
FROM (
  SELECT host,session_id,toStartOfHour(ts) AS hour,max(ts) AS last_usage,sum(cost_usd) AS estimate,
    lagInFrame(sum(cost_usd),1,0) OVER (PARTITION BY host,session_id ORDER BY toStartOfHour(ts)) AS previous,
    lagInFrame(toStartOfHour(ts),1) OVER (PARTITION BY host,session_id ORDER BY toStartOfHour(ts)) AS previous_hour
  FROM transcripts.usage
  WHERE ts >= {from:DateTime64(3)} AND ts < {to:DateTime64(3)} AND cost_usd > 0
    AND match(session_id,'^[0-9a-f-]{36}$')
  GROUP BY host,session_id,hour
) WHERE dateDiff('hour',previous_hour,hour)=1 AND estimate>=10 AND estimate>=4*previous
  AND previous_hour >= {from:DateTime64(3)} AND hour + INTERVAL 1 HOUR <= {to:DateTime64(3)}
ORDER BY estimate-previous DESC,host,session_id LIMIT 5
