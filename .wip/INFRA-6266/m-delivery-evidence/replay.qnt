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
module replay_gate_open {
  import delivery_replay(FAMILY = "gate", INPUTS = List(
    {name:"release",row:0,answer:""}, {name:"close",row:0,answer:""}, {name:"open",row:0,answer:""}, {name:"run",row:1,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_gate_open_active {
  import delivery_replay(FAMILY = "gate", INPUTS = List(
    {name:"close",row:0,answer:""}, {name:"open",row:0,answer:""}, {name:"run",row:1,answer:"ok"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_gate_latest {
  import delivery_replay(FAMILY = "gate", INPUTS = List(
    {name:"close",row:0,answer:""}, {name:"open",row:0,answer:""}, {name:"run",row:0,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_gate_new_approval {
  import delivery_replay(FAMILY = "gate", INPUTS = List(
    {name:"close",row:0,answer:""}, {name:"open",row:0,answer:""}, {name:"approve",row:0,answer:""}, {name:"run",row:1,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_gate_generation {
  import delivery_replay(FAMILY = "gate", INPUTS = List(
    {name:"close",row:0,answer:""}, {name:"leave-workflow",row:0,answer:""}, {name:"rerun",row:0,answer:""}, {name:"run",row:0,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_gate_two_steps {
  import delivery_replay(FAMILY = "gate", INPUTS = List(
    {name:"close",row:0,answer:""}, {name:"close-other",row:0,answer:""}, {name:"open",row:0,answer:""},
    {name:"open-other",row:0,answer:""}, {name:"run",row:1,answer:"ok"}, {name:"run",row:0,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_held_callback {
  import delivery_replay(FAMILY = "merge", INPUTS = List(
    {name:"as-forward",row:0,answer:""}, {name:"write",row:0,answer:""}, {name:"first-launch",row:0,answer:""},
    {name:"register",row:0,answer:""}, {name:"run",row:0,answer:"ok"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_held_callback_retry {
  import delivery_replay(FAMILY = "merge", INPUTS = List(
    {name:"as-forward",row:0,answer:""}, {name:"write",row:0,answer:""}, {name:"first-launch",row:0,answer:""},
    {name:"register",row:0,answer:""}, {name:"callback-fails",row:0,answer:""}, {name:"run",row:0,answer:"ok"},
    {name:"callback-ok",row:0,answer:""}, {name:"run",row:0,answer:"ok"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_held_unnamed {
  import delivery_replay(FAMILY = "merge", INPUTS = List(
    {name:"as-forward",row:0,answer:""}, {name:"write",row:0,answer:""}, {name:"first-launch",row:0,answer:""},
    {name:"register",row:0,answer:""}, {name:"run",row:0,answer:"unnamed"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_held_elsewhere {
  import delivery_replay(FAMILY = "merge", INPUTS = List(
    {name:"as-forward",row:0,answer:""}, {name:"write",row:0,answer:""}, {name:"first-launch",row:0,answer:""},
    {name:"register",row:0,answer:""}, {name:"run",row:0,answer:"elsewhere"}, {name:"ready",row:0,answer:""},
    {name:"run",row:0,answer:"ok"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_held_noholder {
  import delivery_replay(FAMILY = "merge", INPUTS = List(
    {name:"as-forward",row:0,answer:""}, {name:"write",row:0,answer:""}, {name:"first-launch",row:0,answer:""},
    {name:"register",row:0,answer:""}, {name:"run",row:0,answer:"noholder"}, {name:"ready",row:0,answer:""},
    {name:"run",row:0,answer:"ok"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_held_sent_launch {
  import delivery_replay(FAMILY = "merge", INPUTS = List(
    {name:"as-forward",row:0,answer:""}, {name:"sent-at-next-launch",row:0,answer:""}, {name:"write",row:0,answer:""},
    {name:"first-launch",row:0,answer:""}, {name:"register",row:0,answer:""}, {name:"run",row:0,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_pause_ready {
  import delivery_replay(FAMILY = "role", INPUTS = List(
    {name:"pause-on",row:0,answer:""}, {name:"pause-stop",row:0,answer:""}, {name:"write",row:0,answer:""},
    {name:"pause-off",row:0,answer:""}, {name:"run",row:0,answer:"noholder"}, {name:"resume",row:0,answer:""},
    {name:"register",row:0,answer:""}, {name:"ready",row:0,answer:""}, {name:"run",row:0,answer:"noholder"},
    {name:"turn",row:0,answer:""}, {name:"run",row:0,answer:"ok"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_pause_second {
  import delivery_replay(FAMILY = "role", INPUTS = List(
    {name:"pause-on",row:0,answer:""}, {name:"pause-stop",row:0,answer:""}, {name:"write",row:0,answer:""},
    {name:"pause-off",row:0,answer:""}, {name:"pause-on",row:0,answer:""}, {name:"pause-off",row:0,answer:""},
    {name:"run",row:0,answer:"noholder"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_pause_release_before {
  import delivery_replay(FAMILY = "role", INPUTS = List(
    {name:"release",row:0,answer:""}, {name:"pause-on",row:0,answer:""}, {name:"write",row:0,answer:""},
    {name:"pause-off",row:0,answer:""}, {name:"run",row:0,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_pause_release_after {
  import delivery_replay(FAMILY = "role", INPUTS = List(
    {name:"pause-on",row:0,answer:""}, {name:"pause-stop",row:0,answer:""}, {name:"write",row:0,answer:""},
    {name:"pause-off",row:0,answer:""}, {name:"resume",row:0,answer:""}, {name:"register",row:0,answer:""},
    {name:"ready",row:0,answer:""}, {name:"release",row:0,answer:""}, {name:"run",row:0,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_pause_takeover {
  import delivery_replay(FAMILY = "role", INPUTS = List(
    {name:"pause-on",row:0,answer:""}, {name:"pause-stop",row:0,answer:""}, {name:"write",row:0,answer:""},
    {name:"pause-off",row:0,answer:""}, {name:"takeover",row:0,answer:""}, {name:"run",row:0,answer:"noholder"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
module replay_gate_other_approval {
  import delivery_replay(FAMILY = "gate", INPUTS = List(
    {name:"close",row:0,answer:""}, {name:"close-other",row:0,answer:""}, {name:"open",row:0,answer:""},
    {name:"open-other",row:0,answer:""}, {name:"approve-other",row:0,answer:""}, {name:"run",row:1,answer:"-"})) as core
  action init = core::init
  action step = core::step
  invariant safe = core::safe
}
