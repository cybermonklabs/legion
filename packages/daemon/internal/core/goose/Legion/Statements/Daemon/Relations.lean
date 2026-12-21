import Legion.Statements.Daemon.Init
import Perennial.Std.ByteString

noncomputable section
namespace Perennial.github_com.sjawhar.legion.daemon.«internal».core.daemon

section rel
variable [GooseExts]

/-- The Go `daemon.Highest` that holds the Cores `Daemon.Highest` `h`. -/
abbrev highestToGo (h : _root_.Daemon.Highest) : Highest :=
  ⟨stringToGoString h.kind, stringToGoString h.subject, h.episode.toBitVec⟩

/-- The Go `daemon.ID` that holds the Cores `Daemon.ID` `i`. -/
abbrev idToGo (i : _root_.Daemon.ID) : ID :=
  ⟨stringToGoString i.kind, stringToGoString i.subject, i.episode.toBitVec⟩

/-- The Go `daemon.TableEffect` that holds the Cores `Daemon.TableEffect` `a`. -/
abbrev effectToGo (a : _root_.Daemon.TableEffect) : TableEffect :=
  ⟨a.id.toBitVec, stringToGoString a.kind, idToGo a.ref, stringToGoString a.point, a.at_.toBitVec,
    stringToGoString a.to, a.item.toBitVec⟩

/-- The Go `core.Open` that holds the Cores `Core.Open` `o`. -/
abbrev openToGo (o : _root_.Core.Open) : _root_.Perennial.github_com.sjawhar.legion.daemon.«internal».core.Open :=
  ⟨stringToGoString o.kind, stringToGoString o.subject, o.episode.toBitVec, stringToGoString o.owner,
    stringToGoString o.workLimit, o.until.toBitVec⟩

/-- The Go `daemon.Limits` that holds the Cores `Daemon.Limits` `l`. -/
abbrev limitsToGo (l : _root_.Daemon.Limits) : Limits :=
  ⟨l.runner.toBitVec, l.turn.toBitVec, l.start.toBitVec, l.workStart.toBitVec, l.workDeliver.toBitVec⟩

/-- The Go `daemon.Entry` that holds the Cores `Daemon.Entry` `e`. -/
abbrev entryToGo (e : _root_.Daemon.Entry) : Entry :=
  ⟨idToGo e.id, stringToGoString e.owner, e.created.toBitVec, e.workPoint.toBitVec,
    e.alertPoint.toBitVec, e.outagePoint.toBitVec, e.deadline.toBitVec, e.workDue, e.ownerTold,
    e.alerted, e.outage.toBitVec⟩

end rel

end Perennial.github_com.sjawhar.legion.daemon.«internal».core.daemon
