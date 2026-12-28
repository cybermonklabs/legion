package nogotest

import "fmt"

func wrongVerb() {
	fmt.Printf("%d", "x") //nolint:printf
	fmt.Printf("%d", "x") //nolint
}
