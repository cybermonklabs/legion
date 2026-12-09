// These are the model's own events, not a second transition system.
module delivery_replay {
  import delivery_protocol(MAX_EVENTS = 16).* from "./protocol"
  const FAMILY: str
  const INPUTS: List[Event]
  action init = reset(FAMILY, 0)
  action step = if (pc < INPUTS.length()) take(INPUTS.nth(pc)) else take(IDLE)
  invariant safe = broken == Set()
}
module replay_role_no_wake {
  import delivery_replay(FAMILY = "role", INPUTS = List(
    {name:"release",row:0,answer:""}, {name:"write",row:0,answer:""}, {name:"run",row:0,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_role_wake {
  import delivery_replay(FAMILY = "role", INPUTS = List(
    {name:"release",row:0,answer:""}, {name:"wake",row:0,answer:""}, {name:"write",row:0,answer:""}, {name:"run",row:0,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_role_publish {
  import delivery_replay(FAMILY = "role", INPUTS = List(
    {name:"write",row:0,answer:""}, {name:"run",row:0,answer:"ok"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_hook_line {
  import delivery_replay(FAMILY = "hook", INPUTS = List(
    {name:"release",row:0,answer:""}, {name:"slot-off",row:0,answer:""}, {name:"move-back",row:0,answer:""}, {name:"run",row:0,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_status_bound {
  import delivery_replay(FAMILY = "status", INPUTS = List(
    {name:"write",row:0,answer:""}, {name:"run",row:0,answer:"503"}, {name:"tick",row:0,answer:""}, {name:"tick",row:0,answer:""}, {name:"run",row:0,answer:"503"}, {name:"architect-up",row:0,answer:""}, {name:"run",row:1,answer:"ok"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_status_retry {
  import delivery_replay(FAMILY = "status", INPUTS = List(
    {name:"write",row:0,answer:""}, {name:"run",row:0,answer:"503"}, {name:"run",row:0,answer:"503"}, {name:"run",row:0,answer:"503"}, {name:"run",row:0,answer:"503"}, {name:"run",row:0,answer:"503"}, {name:"run",row:0,answer:"503"}, {name:"run",row:0,answer:"503"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_controller_bound {
  import delivery_replay(FAMILY = "controller", INPUTS = List(
    {name:"write",row:0,answer:""}, {name:"run",row:0,answer:"-"}, {name:"tick",row:0,answer:""}, {name:"tick",row:0,answer:""}, {name:"run",row:0,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_leave {
  import delivery_replay(FAMILY = "leave", INPUTS = List({name:"leave",row:0,answer:""})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_review {
  import delivery_replay(FAMILY = "review", INPUTS = List({name:"review",row:1,answer:"ci"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_check_message {
  import delivery_replay(FAMILY = "look", INPUTS = List({name:"message",row:0,answer:""})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_controller_identity {
  import delivery_replay(FAMILY = "controller", INPUTS = List(
    {name:"write",row:0,answer:""}, {name:"controller-register",row:0,answer:""}, {name:"run",row:0,answer:"notlive"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_gate {
  import delivery_replay(FAMILY = "gate", INPUTS = List(
    {name:"release",row:0,answer:""}, {name:"close",row:0,answer:""}, {name:"run",row:0,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
