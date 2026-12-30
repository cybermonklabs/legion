// Runs of planted faults for which the source has none and whose traces a random search seldom meets.
// Each names its fault in its comment and ends with the property that the fault breaks.

  // Fault restore-keeps-memory: the backup holds s1's copy, but not its row. After the restore r1 keeps its row as
  // written, and the bucket's row stays below the copy.
  run restoreKeepsMemoryTest =
    initProfile("mboxRestore").then(publish("A")).then(skips("r1", "s1")).then(pushAny).then(storeAny).then(takeBackup)
      .then(writeRow("r1", "s1")).then(mboxRestore).then(r1Again).expect(NumberCurrent)
  // Fault look-only-at-start: s1's first list and A end by age before r1 reads them, and the list written again at 3
  // names the first. r1 does not look for it, passes A, and tells s1 nothing.
  run lookOnlyAtStartTest =
    initProfile("tinyLost").then(publish("A")).then(rewrite("s1")).then(tick(MAXAGE)).then(ageLog).then(ageLog)
      .then(r1Again).then(handle("r1", "s1", false))
      .then(if (wire == Set()) unchangedAll else pushAny.then(storeAny))
      .then(handle("r1", "s1", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(finish("r1")).expect(AtLeastOnce)
  // Fault list-before-place: s1's list is in the log before the slice has a place. That list and A end by age, so the
  // first owner starts above them and knows of no gap.
  run listBeforePlaceTest =
    initProfile("tinyLost").then(publish("A")).then(rewrite("s1")).then(tick(MAXAGE)).then(ageLog).then(ageLog)
      .then(reconnect("r2")).then(readIds("r2")).then(takeover("r2")).expect(AtLeastOnce)
