//go:build testhooks

package apitest

const TypedInsertSpec = ":::requirement{#r1}\nThe read succeeds.\n:::\n\n" +
	":::ask{#a1 urgency=\"med\"}\nWhich transport?\n\n- NATS\n- HTTP\n:::\n\n" +
	"After.\n"
