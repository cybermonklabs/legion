import Cores.Sessions.Codec

/-!
# `Sessions.roundtrip`: the round trip Go's codec test runs

Type number `n` is the `n`-th structure of `Sessions.Types`, counted from 0, as Go's
`internal/core/sessions/leancopy.Types` lists them: decode, mark at place 0, encode.
-/

namespace Sessions

open Codec

def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked Target b
  | 1 => marked SavedCopy b
  | 2 => marked Op b
  | 3 => marked Issue b
  | 4 => marked Want b
  | 5 => marked Conversation b
  | 6 => marked Replace b
  | 7 => marked Work b
  | 8 => marked Facts b
  | 9 => marked Agent b
  | 10 => marked PodHold b
  | 11 => marked Wait b
  | 12 => marked Pending b
  | 13 => marked State b
  | 14 => marked Limits b
  | 15 => marked Desired b
  | 16 => marked IssueFacts b
  | 17 => marked Admitted b
  | 18 => marked ReplacePod b
  | 19 => marked Drift b
  | 20 => marked PodSeen b
  | 21 => marked Need b
  | 22 => marked Retry b
  | 23 => marked WaitDeclared b
  | 24 => marked WaitEnded b
  | 25 => marked Asked b
  | 26 => marked Ended b
  | 27 => marked PodEnded b
  | 28 => marked Process b
  | 29 => marked Inventory b
  | 30 => marked Stale b
  | 31 => marked Registered b
  | 32 => marked RegisterRefused b
  | 33 => marked AgentLaunch b
  | 34 => marked Spawned b
  | 35 => marked StartRefused b
  | 36 => marked Stopped b
  | 37 => marked Frozen b
  | 38 => marked Thawed b
  | 39 => marked Saved b
  | 40 => marked Released b
  | 41 => marked Restored b
  | 42 => marked ReplaceAsked b
  | 43 => marked Fail b
  | 44 => marked WorkPoint b
  | 45 => marked ReleaseKept b
  | 46 => marked Event b
  | 47 => marked StartSession b
  | 48 => marked StopSession b
  | 49 => marked PodWork b
  | 50 => marked SavedWork b
  | 51 => marked Up b
  | 52 => marked Down b
  | 53 => marked AgentFacts b
  | 54 => marked Tell b
  | 55 => marked Wake b
  | 56 => marked Effect b
  | 57 => marked Refusal b
  | _ => none

end Sessions
