package daemon

type apiPage[Row any] struct {
	Items *[]Row `json:"items"`
}

func pageOf[Row any](rows *[]Row) *apiPage[Row] {
	return &apiPage[Row]{Items: rows}
}
