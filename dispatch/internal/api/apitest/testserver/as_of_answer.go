//go:build testhooks

package testserver

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/asof"
)

// ValidAbsent refuses pointers that fields, the list the route named route declares, does not
// hold, and names each one with the route.
func ValidAbsent(route string, fields []asof.AbsentField, pointers []string) error {
	var unknown []string
	for _, pointer := range pointers {
		if !slices.ContainsFunc(fields, func(field asof.AbsentField) bool { return field.Pointer == pointer }) {
			unknown = append(unknown, pointer)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	return fmt.Errorf("%s declares no absent field %s", route, strings.Join(unknown, ", "))
}
