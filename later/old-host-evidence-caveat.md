# Old-host SQL fence evidence limit

The reported pass of `outage/old-host-fence` in [run 52517701110](https://github.com/cybermonklabs/legion/actions/runs/52517701110), product `a284c746`, does not prove the exclusive host's exit or the absence of late `done`.
Its `old-host-ended-stderr.log` lines 2 and 8 show `[Unhandled Rejection] SessionLeaseLostError`.
The scratch save wrapper returned a new rejecting async promise without a rejection observer after Oh My Pi had already stopped tracking new promises.
The fatal handler can start plugin shutdown and close its relay before the exclusive-stop path, so the driver's own gate can explain those observations.
The refused lease write and unchanged SQL journal remain observations, but the whole schedule cannot carry as a qualifying proof.

`RereadPiPodFenceFixture` found this from pinned source and the actual saved stderr; the tester read those stderr lines.
`RepairPiPodFenceProof` changed both scratch wrappers to return the observed promise without an extra async wrapper, attached a rejection observer, and added a no-unhandled-rejection assertion before exit and `done` oracles.
No revised fixture was run yet.
The repaired C needs the corrected local schedule and the independent-container candidate/control pair.
No old-C rerun starts.
