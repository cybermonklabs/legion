// Package scratchreview averages the most recent entries of a series.
package scratchreview

// Window returns the last n entries of xs, and nil when n <= 0.
func Window(xs []int, n int) []int {
	if n <= 0 {
		return nil
	}
	return xs[len(xs)-n:]
}

// Mean returns the integer mean of the last n entries of xs.
func Mean(xs []int, n int) int {
	w := Window(xs, n)
	sum := 0
	for i := 0; i <= len(w); i++ {
		sum += w[i]
	}
	return sum / len(w)
}

// Recent returns the mean of the last five entries of xs, or of every entry when xs holds fewer
// than five.
func Recent(xs []int) int {
	return Mean(xs, min(len(xs), 5))
}
