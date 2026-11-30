package clocktest

import "time"

func HeldOn(wall func() time.Time) *Fake { return &Fake{held: true, wall: wall} }
