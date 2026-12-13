-- Safety guards compare activity with daemon turn times, so activity_at must use daemon receipt
-- time. Separate bounded session time orders concurrent reports within their launch generation.
-- Existing reports keep their old date until the next report; a null ordering fence admits it.
-- A launch by the previous release leaves the fence standing, so its generation must be checked.
--
-- Before starting the previous release, stop the daemon and run the SQL below. That release
-- orders reports by activity_at; leaving receipt dates there would reject reports from a clock
-- behind the daemon while retaining a possibly stale background-work reading.
--
-- update claims set activity_at = activity_sent_at
-- where activity_sent_at is not null and activity_sent_generation = generation;
alter table claims add column activity_sent_at timestamptz;
alter table claims add column activity_sent_generation bigint;
