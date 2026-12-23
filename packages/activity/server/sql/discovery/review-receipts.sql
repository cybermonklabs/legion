SELECT concat(repository,'#',toString(number)) AS episode_key,
  concat(repository,' #',toString(number), ': concentrated review activity') AS title,
  concat(toString(uniqExact(JSONExtractUInt(payload,'review_id'))),' distinct GitHub reviews recorded in 24 hours. Compare the revisions before interpreting them as repeated work.') AS reason,
  max(received_at) AS occurred_at, argMax(JSONExtractString(payload,'url'),received_at) AS evidence,
  argMin(JSONExtractString(payload,'url'),received_at) AS other_evidence
FROM events.github_deliveries_public
WHERE received_at >= {from:DateTime64(3)} AND received_at < {to:DateTime64(3)} AND kind='review' AND action='submitted' AND number>0
  AND JSONExtractUInt(payload,'review_id')>0 AND JSONExtractString(payload,'url')!=''
GROUP BY repository,number HAVING uniqExact(JSONExtractUInt(payload,'review_id')) >= 8
ORDER BY uniqExact(JSONExtractUInt(payload,'review_id')) DESC,repository,number LIMIT 5
