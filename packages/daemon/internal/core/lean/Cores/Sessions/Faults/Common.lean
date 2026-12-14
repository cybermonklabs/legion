import Cores.Sessions.Properties

/-! The limits and the events the planted faults' sequences share. -/

namespace Sessions.Faults

/-- `sessions.Defaults()` with no plugin floor and no drift lists. -/
def lf : Limits :=
  {
    registerBound := 360000, readyBound := 360000, stopBound := 10000, stopRetry := 30000, probeInterval := 30000,
    launchFailureLimit := 3, launchWindow := 3600000, launchBackoff := 2000, launchBackoffDoublings := 5,
    launchBackoffMax := 64000, controllerRetryFirst := 60000, controllerRetryMax := 1800000,
    controllerSessionEnds := 2, podLoadBound := 120000, podLoadSettle := 30000, rateBurst := 1,
    rateExemptAfter := 600000, drainBound := 1800000, opRetryFirst := 60000, opRetryMax := 600000 }

def issueIn (at_ : Core.Time) (k : String) (status : Status) (rank : Int64) (pod : String := "") : Event :=
  { kind := EventIssueFacts, «at» := at_, issueFacts := { issue := k, status, rank, owners := ["arch"], pod } }

def admit (at_ : Core.Time) (k : String) (n : Int64) : Event :=
  { kind := EventAdmitted, «at» := at_, admitted := { issue := k, admission := n } }

def want (at_ : Core.Time) (a k : String) (wants : List Want) : Event :=
  { kind := EventDesired, «at» := at_, desired := { agent := a, issue := k, noPlugin := true, wants } }

def boot (at_ : Core.Time) (a : String) (launch : Int64) : List Event :=
  [{ kind := EventRegistered, «at» := at_, registered := { agent := a, launch, session := "s-" ++ a } },
   { kind := EventReady, «at» := at_, ready := { agent := a, launch } }]

def work (at_ : Core.Time) (a : String) (w : Work) : Event := { kind := EventWork, «at» := at_, agent := a, work := w }

def stepWant : List Want := [{ reason := ReasonStep, ref := "T1" }]

end Sessions.Faults
