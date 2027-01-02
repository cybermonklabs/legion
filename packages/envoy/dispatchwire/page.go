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

// List is one page of a list that names its next page. A list that says more embeds it.
type List[T any] struct {
	Items []T     `json:"items" nullable:"false"`
	Total int     `json:"total" doc:"How many things the filters keep, of those that the caller may see."`
	Next  *string `json:"next" doc:"The address of the next page, to be sent as it stands. It is null on the last page and with limit=0."`
}

// PageQuery names one page of an offset-paged list.
type PageQuery struct {
	Limit  int `query:"limit"`
	Offset int `query:"offset"`
}

// AsOfQuery names when a historical read took place.
type AsOfQuery struct {
	AsOf string `query:"as_of"`
}
