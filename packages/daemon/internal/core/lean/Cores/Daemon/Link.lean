import Cores.Daemon.TableLink
import Cores.Delivery.Link
import Cores.Daemon.DeliveryLink
import Cores.Sessions.Link
import Cores.Daemon.SessionsLink

/-!
# `Daemon.Link`: the archive the daemon package's test binary links

The test binary of `internal/core/daemon` links the exports of the table (`Daemon.TableLink`), of the
delivery core's place (`Daemon.DeliveryLink`), of the sessions core's place (`Daemon.SessionsLink`)
and of both cores (`Delivery.Link`, `Sessions.Link`), which `internal/core/delivery/leancopy` and
`internal/core/sessions/leancopy`, imported for their generators and codecs, name. This module
exports nothing of its own: `lake build Cores.Daemon.Link:archive` writes the one archive that holds
them all.
-/
