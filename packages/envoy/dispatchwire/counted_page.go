package dispatchwire

// CountedPage is one page of an offset-paged list as Dispatch answers it: its rows, null for none,
// and the total of the list. A nil Total marks an answer that is not a list, which a reader of the
// whole list refuses.
type CountedPage[T any] struct {
	Items []T  `json:"items"`
	Total *int `json:"total"`
}
