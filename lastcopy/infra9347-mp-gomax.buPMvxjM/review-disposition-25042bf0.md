Disposition of the smaller findings in [the exact-head review](https://github.com/cybermonklabs/legion/pull/14037#pullrequestreview-6509600400):

1. The log reports that a pass read two live processes, not which ones. The description now says what the test observes. The existing database and JetStream assertions still decide whether the expected builds were announced; the duplicate-event control fails the JetStream assertion.
2. The description now names `25042bf0`, reports all three trials, and describes independent page fixtures rather than the earlier shared groups.
3. The stage counter records entry. The three named tests separately check that each stale update is applicable, leaves the live room unchanged and does not move the stored head. In each separately planted case, both the live-room and stored-head assertions failed.
4. The expected depth and tuple-kind values are outside the diff. Both checks remain; neither is presented as an independently planted control.

One pinned-main run does not establish a target-wide speedup. Seven measurements still exceeded 30 seconds after excluding slot waits.
