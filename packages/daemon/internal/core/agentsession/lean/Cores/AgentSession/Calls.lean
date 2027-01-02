import Cores.AgentSession.Types

namespace AgentSession

def known (calls : List Call) (id : String) : Bool :=
  calls.any fun c => c.id == id

def hasStatus (calls : List Call) (id : String) (st : CallStatus) : Bool :=
  calls.any fun c => c.id == id && c.status == st

def hasOpen (calls : List Call) (id : String) : Bool :=
  calls.any fun c => c.id == id && c.status != .done

def anyOpen (calls : List Call) : Bool :=
  calls.any fun c => c.status != .done

def mayRun (calls : List Call) (id : String) : Bool :=
  (calls.all fun c => c.id != id || c.status == .planning || c.status == .planned) && known calls id

def killList (calls : List Call) : List String :=
  (calls.filter fun c => c.status == .planned || c.status == .started).map (·.id)
end AgentSession
