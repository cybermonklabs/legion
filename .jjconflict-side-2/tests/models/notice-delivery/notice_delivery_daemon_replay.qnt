module notice_delivery_daemon_path {
  const LOST: bool
  import notice_delivery(BUDGET = { churn: 1, ctrl: 0, losses: 1 }, SKEWS = Set(0)) as M from "./notice_delivery"
  var phase: int
  var witness: bool

  action init = all { M::init, phase' = 0, witness' = false }

  action carry(lose: bool): bool = {
    nondet r = M::rows.filter(r => not(r.carried)).oneOf()
    M::carry(r, false, lose)
  }

  action answer = {
    nondet a = M::answers.oneOf()
    M::answer(a)
  }

  action step = all {
    phase' = phase + 1,
    witness' = if (LOST)
      M::notice.held and M::copies.exists(c => c.state == M::STORED)
    else M::deliveredOnRepublish,
    any {
      all { phase == 0, not(M::keepFor), M::role.live == LOST, M::tellHolder(M::ROLE) },
      all { phase == 1, M::tellHolder(M::CTRL) },
      all { phase == 2, M::raise },
      all { phase == 3, carry(LOST) },
      all { phase == 4, answer },
      if (LOST) all { phase == 5, M::tick } else any {
        all { phase == 5, M::roleChanges },
        all { phase == 6, M::role.live, M::tick },
        all { phase == 7, carry(false) },
        all { phase == 8, answer },
        all { phase == 9, nondet c = M::copies.oneOf() M::ack(c) },
        all { phase == 10, M::tick },
      },
    },
  }
}

module notice_delivery_daemon_republish {
  import notice_delivery_daemon_path(LOST = false).*
}

module notice_delivery_daemon_maybe_stored {
  import notice_delivery_daemon_path(LOST = true).*
}
