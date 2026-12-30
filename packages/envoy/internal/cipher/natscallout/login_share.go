package natscallout

import "math/rand/v2"

const leastLoginShare = 0.7

// DrawLoginShare is a random share from 0.7 to 1 (Deps.LoginShare), so two processes of one service
// that signed in at one moment sign in again at different ones.
func DrawLoginShare() float64 { return loginShare(rand.Float64()) }

func loginShare(random float64) float64 { return leastLoginShare + (1-leastLoginShare)*random }
