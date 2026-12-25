package runtime

type PodImage int

const (
	PodImageUnread PodImage = iota
	PodImageConfigured
	PodImageOther
)
