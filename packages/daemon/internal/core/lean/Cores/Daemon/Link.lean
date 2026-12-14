import Cores.Daemon.TableLink
import Cores.Delivery.Link
import Cores.Daemon.DeliveryLink

/-!
# `Daemon.Link`: the archive the daemon package's test binary links

The test binary of `internal/core/daemon` links the exports of the table (`Daemon.TableLink`), of the
routed step (`Daemon.DeliveryLink`) and of the delivery core (`Delivery.Link`), which
`internal/core/delivery/leancopy`, imported for its generator and codec, names. This module exports
nothing of its own: `lake build Cores.Daemon.Link:archive` writes the one archive that holds them all.
-/
