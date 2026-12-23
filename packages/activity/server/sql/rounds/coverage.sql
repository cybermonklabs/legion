WITH
    fromUnixTimestamp64Milli({fromMs:Int64}, 'UTC') AS lower,
    fromUnixTimestamp64Milli({toMs:Int64}, 'UTC') AS upper
SELECT countIf(kind = 'review') > 0 AS reviewReceipts,
    countIf(kind IN ('check', 'checks', 'job')) > 0 AS checkReceipts
FROM events.github_deliveries_public
WHERE repository = {repo:String} AND received_at >= lower AND received_at <= upper
    AND kind IN ('review', 'check', 'checks', 'job')
LIMIT 1
SETTINGS max_memory_usage = 1500000000
