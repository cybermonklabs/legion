// Package recentmean averages the most recent entries of a series.
package recentmean

// Window returns the last n entries of xs. n must satisfy 0 < n <= len(xs).
func Window(xs []int, n int) []int {
	return xs[len(xs)-n:]
}

// Mean returns the integer mean of the last n entries of xs, and 0 when n <= 0. n must not
// exceed len(xs).
func Mean(xs []int, n int) int {
	if n <= 0 {
		return 0
	}
	w := Window(xs, n)
	sum := 0
	for i := 0; i <= len(w); i++ {
		sum += w[i]
	}
	return sum / len(w)
}

// Recent returns the mean of the last five entries of xs, or of every entry when xs holds fewer
// than five, and 0 when xs is empty.
func Recent(xs []int) int {
	return Mean(xs, min(len(xs), 5))
}
