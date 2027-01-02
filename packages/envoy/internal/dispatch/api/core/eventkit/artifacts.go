package eventkit

import (
	"math"
)

const MaxIntegerColumn = math.MaxInt32

func FitsIntegerColumn[N int | int64](number N) bool {
	return number <= MaxIntegerColumn
}
