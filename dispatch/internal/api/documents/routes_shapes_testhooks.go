//go:build testhooks

package documents

type liveWritePauseQuery struct {
	Wait string `query:"wait"`
}

type socketPauseQuery struct {
	Wait string `query:"wait"`
}

type writePauseQuery struct {
	Wait string `query:"wait"`
}
