//go:build testhooks

package graphstore

// AttributeStructsDeclaring answers how many of this package's attribute structs declare supertag
// (storeAttributeShapes): one for a supertag ReadAnyNode decodes, none for one it refuses.
func AttributeStructsDeclaring(supertag string) int {
	count := 0
	for _, shape := range storeAttributeShapes {
		if shape.declares(supertag) {
			count++
		}
	}
	return count
}
