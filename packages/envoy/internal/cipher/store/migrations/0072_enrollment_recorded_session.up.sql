-- The agent session the session watch recorded on a person's pod's Sandbox when the pod enrolled,
-- which the cluster proved (podperson.Persons.PersonAndSandboxOfPodWithSnapshot). NULL for every
-- other enrollment, and for a person's pod whose Sandbox the cluster did not prove one of.
alter table enrollments add column recorded_session text;
