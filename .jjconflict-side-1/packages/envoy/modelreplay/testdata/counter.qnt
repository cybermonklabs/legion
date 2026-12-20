module counter {
  var count: int

  action init = count' = 0
  action step = {
    nondet delta = oneOf(Set(1, 2))
    count' = count + delta
  }
}
