# #13157 driven return-window observations

Parent executed the five added scratch probes at production commit `9cd6f8f06364497ef25323cb25ed0ec41d9713fd`, frozen main `a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7`, with comparator SHA-256 `04f89f468fd36bb3222ff0e20c577991a327819ae476371eef39bbdaed6d442c`.

Command from `packages/pi-envoy`:

```sh
flock -o /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern 'compares a driven T frame before and after release'
```

Output: 3 pass, 2 fail, 118 filtered out, 13 assertions; 5.88 s Bun duration in this pod. The assertions compare actual frame fates, not an empty comparator verdict. Full output is retained separately. The seeds remain red; no comparator allowance changed.

- Seed 5 #117 proves a head-only missed T frame on A's return: the head answers `not shown, received,done`; main answers `shown, received`. After known/known reads and heartbeat, a distinct second frame is `not shown, received,done` on both. The first loss is not repaired by convergence. A production cause fix and a narrow regression/control are in progress before this PR's corrective push.
- Seed 3 #342 fails equality in the safe direction after release: the head answers `shown, received`; main answers `not shown, received,done`. Its first frame has no relay on both. This is not a reason to regress the head.
- The other three equality probes pass, but their raw states and frame fates still bound any claim. Equal no-relay or skipped frames do not establish entitlement preservation.

The earlier source-only classification is in `13157-seed-causal.md`. It retains the eight unexplained seed rows and eleven required grant-based answer rows. In particular, seed 5 #5/#117/#261 are not demonstrated cancellation of the caller's pending debt. No green seeded-suite claim is made. Seed 5 #77 and 503-before-switch stay required part-2 work.
