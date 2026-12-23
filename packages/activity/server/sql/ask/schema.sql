SELECT database, table, name, type FROM system.columns
WHERE (database = 'events' AND endsWith(table, '_public')) OR database = 'transcripts'
ORDER BY database, table, position LIMIT 4000
