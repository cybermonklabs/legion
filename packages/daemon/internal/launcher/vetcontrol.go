package launcher

import "fmt"

// vetControl is a planted Printf misuse: go vet must refuse it.
func vetControl() { fmt.Printf("%d\n", "x") }
