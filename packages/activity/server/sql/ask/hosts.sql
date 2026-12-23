SELECT DISTINCT host
FROM transcripts.loads
WHERE loaded_at >= now() - INTERVAL 120 DAY AND host != ''
ORDER BY host LIMIT 1001
