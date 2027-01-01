//go:build testhooks

package apitest

const ReadAsk = ":::ask{#transport urgency=\"high\" multiple=\"false\"}\nWhich transport?\n\n" +
	"- REST: Matches the platform\n- gRPC: Adds streaming\n:::\n"
