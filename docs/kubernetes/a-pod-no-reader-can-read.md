# A pod no reader can read

The daemon closes eligible pods, replaces issue pods during updates and carries out authorized project pod releases without inspecting their workspaces.
During an issue pod update, it still asks each eligible claim to push its work and answer `ready_for_update`.
Push work you need or copy it off the pod before the pod is deleted.
See [Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses), [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod) and [Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods) for those operations.

The no-reader confirmation and records routes are retired.
`GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record` omit `podReleaseRecords`.
The database retains the old no-reader observations and confirmations.
For the historical records and how to export them before rolling back their migration, see [Rolling back the release that keeps a pod no path can read until a person confirms](../rollbacks/20261207034849_workspace_no_reader.md#rolling-back-the-release-that-keeps-a-pod-no-path-can-read-until-a-person-confirms).
