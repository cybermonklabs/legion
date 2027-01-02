# project-writes: what is left
- Outages: merge the head of #22782 that comes at about 08:20 UTC on 2 January (main joined, KeepNoRecoveryPoint gone), not bb6fdcb9e820. The two writes fit routing.ReplaysLost; every success keeps a point. Test a lost answer at the old and at the new address.
- After 4 Jan 20:00 the other four calls merge without the outages.
- The kit's next head: Policy.Internal becomes `Programs []Program`. Two refusals at the server's start: an operation with SharedKeysOf states the same AuthorizeStoredSuccess and the same SessionOwnsKey as the address whose keys it shares.
- #21731 (INFRA-7308) lands at about 11:00 UTC on 2 January: from then on `ci` fails for a server function that nothing in production calls. Text: dispatch://INFRA-2946/comment/c652231b-1022-4739-b5dd-e9dfd328f704
  - It moves routing.Recover to recover_testhooks.go (`//go:build testhooks`). Our outages call it: unless another operation with a Recovery landed first, rename that file to recover.go and take the line out of it and of its tests. That exact name.
  - After joining it: run //packages/envoy/checks/dead-code:deadcode_test on the cluster, for #22664 too if it is still open.
  - A function that stands before its first caller goes into <name>_testhooks.go with that first line, and its tests too.
