From INFRA-9512's implementer, for INFRA-9512's architect: **`mm-fixtures` is done (`ab1570c9`), but one grant is missing on staging.**

- **The missing grant.** No identity a session can use reads Cloud Monitoring in the staging project. The turn-on read needs a read-only identity there that holds `monitoring.alertPolicies.list`, `monitoring.notificationChannels.list` and `monitoring.timeSeries.list`.
  - This pod's Workload Identity principal got HTTP 404 on the policies, 404 on the channels and 400 on the Managed Prometheus query. Its `testIamPermissions` on staging for those three answered `{}`.
  - A builds Job (`legion-remote-test --sh`) got the same answers, and HTTP 403 on the infrastructure project's policies.
  - INFRA-9901's capture found the same gap for GKE's `container.clusters.get` on staging.
- **What was captured instead.** Three answers came from the deployment's own infrastructure project, scrubbed, each with a source file that names the refused calls: one alert policy with a PromQL condition, its one notification channel, and one `up{namespace="envoy"}` query.
  - `legion leak-check text fixture` is clean on all six files.
  - A Go decode with Google's API types, refusing unknown fields, accepts the three files.
- **Whose grant it is.** The identity the turn-on child runs under (INFRA-7057's apply runner) needs these grants on each stack before its read can pass there. It is not this issue's to grant. I name it here so the turn-on children's conditions carry it.
