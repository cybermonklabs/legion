-- When today's servers alone answered that no connection is left, while the same login may still have one on the
-- new servers. The row stays open until the longest login from before its end is over.
alter table nats_cuts add column answered_at timestamptz;
