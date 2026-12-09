module hold_scenarios {
  pure val TRIP = List("refuse0", "refuse0", "refuse1")
  // Row 0 remains unrestricted. Every row below is also possible in row 0.
  pure val SCRIPTS = List(
    List(),
    TRIP,
    List("second", "second", "second").concat(TRIP).concat(List("tick", "tick", "late")),
    TRIP.concat(List("issue", "pass", "late")),
    TRIP.concat(List("tick", "refuse1", "late", "pass")),
    TRIP.concat(List("second", "second", "late", "tick", "tick")),
    List("refuse0", "refuse0", "refuse0"),
    TRIP.concat(List("second", "first")),
    TRIP.concat(List("worker", "controller", "person")),
    List("silent0", "silent0", "report0", "report0", "launch0", "refuse0", "report0", "past0"),
    List("second").concat(TRIP).concat(List("pass")),
    List("first", "first", "first", "second", "tick", "tick", "first", "tick", "tick"),
    List("second", "second", "leave0", "second", "tick", "tick", "leave0"),
    List("second", "second", "bind0", "rebind0", "tick", "tick", "leave0", "callback0", "bind0"),
    List("second", "first", "second", "mark1", "mark1", "tick", "tick", "mark0"),
    List("second", "second", "second", "second", "tick", "tick", "tick"),
    List("second", "second").concat(TRIP).concat(List("tick", "tick", "tick", "tick")),
    TRIP.concat(List("second", "restart", "report0", "report1", "person")),
    TRIP.concat(List("tick", "refuse1", "late", "pass")),
    TRIP.concat(List("issue", "pass", "late")),
    // Closed window boundary (60 seconds), then strictly outside it.
    List("refuse0", "refuse0", "tick", "tick", "refuse1"),
    List("refuse0", "refuse0", "tick", "tick", "tick", "refuse1"),
    // A pending turn emptied by Leave is spent; an unbound place still gets its Let.
    List("second", "second", "leave0", "tick", "tick", "second", "tick", "tick", "bind0"),
    // Detach and rebind use the very same place, not a second reservation.
    List("second", "second", "bind0", "detach0", "tick", "tick", "bind0"),
    // Callback remains callable after Leave; its next decision can re-enter the pacer.
    List("second", "second", "bind0", "tick", "tick", "leave0", "callback0", "first", "leave0"),
    List("second", "second", "second", "second", "late"),
    TRIP.concat(List("late", "late")),
    List("second", "second", "leave0", "bind0", "mark0", "leave0"),
    List("second", "bind0", "mark0", "leave0", "detach0"),
    List("refuse0", "tick", "tick", "tick", "report0", "refuse1", "refuse1"),
    // 30-32: independently reproduced partial refill and discarded-token cases.
    List("second", "tick", "second", "second"),
    List("second", "second").concat(TRIP).concat(List("late")),
    TRIP.concat(List("first", "second", "tick", "late")),
    // 33-36: v50 dates, arrival order, newest span, and two-window retention.
    List("silent0", "tick", "silent0", "refuse1", "report0"),
    List("silent0", "silent0", "silent1", "tick", "report1", "report0"),
    List("silent0", "silent1", "tick", "silent1", "tick", "silent1", "report1", "report0"),
    List("refuse0", "tick", "refuse1", "silent0", "tick", "tick", "report0"),
    // 37-40: stale end, expired-before-timer, clock admission, undelivered release.
    TRIP.concat(List("tick", "refuse1", "tick", "tick", "tick")),
    TRIP.concat(List("first", "elapse", "second", "service")),
    TRIP.concat(List("issue", "tick")),
    List("second", "second", "bind0", "tick", "tick", "restart", "bind0"),
    // 41-44: first entry versus continuation, list overflow, reordered payload.
    TRIP.concat(List("owe-entry", "converge-new")),
    TRIP.concat(List("owe-continuation", "converge-existing")),
    List("refuse1", "silent0", "silent0", "silent0", "silent0", "silent0", "silent0", "silent0", "silent0", "silent0", "report0"),
    List("silent0", "silent0", "report0", "past0")
  )
  pure def rateAt(row: int): int = if (row == 7) 0 else 1
  pure def burstAt(row: int): int = if (Set(5, 11, 15, 25, 30, 32).contains(row)) 2 else if (row == 27) 0 else 1
  pure def jitterAt(row: int, pc: int): int = if ((row == 15 and pc == 2) or (row == 31 and pc == 1)) 1 else 0
}
