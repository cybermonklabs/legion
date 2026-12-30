package planted

import "fmt"

func wrongVerb() {
	fmt.Printf("%d", "x")
	fmt.Printf("%d", "x") //nolint:printf
	fmt.Printf("%d", "x") //nolint
}
