-- The agent session the session watch recorded on a person's pod's Sandbox, which the cluster
-- proved when the pod enrolled or at a later renewal or enrollment of it; the first one read stays.
-- NULL for every other enrollment, and for a person's pod whose Sandbox the cluster has proved none
-- of.
alter table enrollments add column recorded_session text;
