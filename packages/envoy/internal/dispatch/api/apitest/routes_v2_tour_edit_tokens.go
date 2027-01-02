//go:build testhooks

package apitest

const (
	HeldTourQuestion   = ":::ask{#held-way}\nWhich way is still open?\n\n- North: By the hills.\n- South: By the sea.\n:::\n"
	ClosedTourQuestion = ":::ask{#closed-way}\nWhich way was chosen?\n\n- East: By the road.\n- West: By the river.\n:::\n"
)
