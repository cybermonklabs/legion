-- Run by hand outside a transaction. Reads can fall back to the narrower dismissed index.
drop index concurrently if exists user_threads_dismissed_covering;
