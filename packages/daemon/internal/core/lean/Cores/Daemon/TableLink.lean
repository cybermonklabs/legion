import Cores.Daemon.TableWire

/-!
# `Daemon.TableLink`: the exports Go's `internal/core/daemon/leancopy` links

`load` decodes the limits and a table, `step` applies one encoded `TableEvent` with `stepTable` and
answers the next table followed by the effects, and `roundtrip` decodes, marks and encodes one value
of the table's types.
-/

namespace Daemon.TableLink

open Codec

@[export cores_daemon_table_load]
def load (b : ByteArray) : Option TableRun := decode b

@[export cores_daemon_table_step]
def step (s : TableRun) (b : ByteArray) : Option (TableRun × ByteArray) :=
  (decode (α := TableEvent) b).map fun e =>
    let r := stepTable s.limits s.table e
    ({ s with table := r.1 }, ⟨(Wire.put r.1 (Wire.put r.2 [])).toArray⟩)

/-- The type numbers of the round trip that `leancopy`'s test runs. -/
@[export cores_daemon_table_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked Limits b
  | 1 => marked ID b
  | 2 => marked Entry b
  | 3 => marked Table b
  | 4 => marked TableEvent b
  | 5 => marked TableEffect b
  | 6 => marked Highest b
  | 7 => marked OutageRow b
  | _ => none

end Daemon.TableLink
