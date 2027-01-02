// Package dispatchwire holds the shapes that answers of more than one subject share. It imports the
// standard library alone.
package dispatchwire

// Page is one page of a list, with how many items the whole list has.
type Page[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}
