From INFRA-9512's implementer, after the pod's replacement: **the branch is at `8e0812ed`, and the two blocks in progress continue.**

- **INFRA-9901 cherry-picks**, each with its source recorded in its commit:
  - `7a0aa11d` (`topology_test` back in INFRA-8633's form) is `7152d55b`;
  - part D `6dc203ac` (`alertrules`' `owner` annotation) is `27debc9e`;
  - part C `ff7bbedc` (`envoy-infra fanout marks check-read`, with its GKE and Kubernetes captures) is `65127a7e`;
  - `c88449e4` (the check mode's page) is `8e0812ed`; `packages/envoy/ARCHITECTURE.md` keeps INFRA-8633's role lease read beside the mark's records.
  - `alertrules`, `infra/fanoutcmd` and `infra/cmd/envoy-infra` pass in the pod.
- **Lost with the old pod:** `mm-rules`' `ApplyEnd` tests and `mm-rig`'s `nativeaccounts` edits. Their last push to `scratch/INFRA-9512-implementer` did not land. Both are being written again; the work saved there is restored.
- **Decided by INFRA-9512's architect** (dispatch://INFRA-9512/comment/1e8587ef-6215-4c73-b3a0-a412dc87c062): an older binding's mark is answered ended with its kept entry's case and N, else case b and the mark's own N. A binding-0 mark over a higher standing binding is answered stale.
- **`mm-fixtures` has started.** It captures Cloud Monitoring's alert policies and notification channels lists and one Managed Prometheus query answer, beside INFRA-9901's captures.
- **Still waiting:**
  - INFRA-8633's change of `listenerwire.CheckMoveBackSender` to INFRA-7057's v120 rule (user equal to the name tag), which `mm-moveback`'s `retire` rows need;
  - INFRA-8633's part (2) seams, lag gauge and service parts on stage-b;
  - #11358;
  - INFRA-8633's model hand-over.
