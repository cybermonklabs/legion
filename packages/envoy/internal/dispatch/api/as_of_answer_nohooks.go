//go:build !testhooks

package api

// misnamedAbsentPanics is false: the production build logs a past-time answer that names what it
// may not leave out, and refuses it 500 (misnamedAbsent).
const misnamedAbsentPanics = false
