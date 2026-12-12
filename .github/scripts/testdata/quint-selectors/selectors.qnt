module selector_fixture {
  var x: int
  action init = x' = 0
  action inductiveInit = x' = 1
  action emptyInit = all { false, x' = 0 }
  action step = x' = x
  action badStep = x' = if (x == 1) 2 else x
  val safe = x < 2
  val never = false
}
