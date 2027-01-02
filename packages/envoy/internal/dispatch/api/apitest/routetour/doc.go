//go:build testhooks

// Package routetour holds the tour of the /api/v2 routes: for each route the request that succeeds and the requests it refuses (TourSteps),
// each in a world of its own, and the register that other packages add their steps to (AddTourSteps).
package routetour
