-- Run by hand outside a transaction after restoring the narrow indexes as described in the store README.
drop index concurrently if exists user_threads_dismissed_covering;
