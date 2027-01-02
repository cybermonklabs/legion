package main

import (
	"fmt"

	process "os"
)

func init() {
	fmt.Println(len(process.Environ()))
}
