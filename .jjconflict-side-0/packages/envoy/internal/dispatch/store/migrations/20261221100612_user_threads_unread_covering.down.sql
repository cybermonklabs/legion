-- Run by hand outside a transaction. Reads can fall back to the narrower unread index.
drop index concurrently if exists user_threads_unread_covering;
