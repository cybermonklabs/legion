package routes

import "testing"

func SetServiceAccountCA(t testing.TB, path string) {
	old := serviceAccountCA
	serviceAccountCA = path
	t.Cleanup(func() { serviceAccountCA = old })
}
