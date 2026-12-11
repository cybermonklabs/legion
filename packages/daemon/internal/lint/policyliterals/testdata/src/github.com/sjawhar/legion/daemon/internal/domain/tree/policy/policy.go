package policy

var (
	_ = "two words" // want ".+"
	_ = "deux\t mots" // want ".+"
	_ = `mañana será` // want ".+"
	_ = "one"
	_ = "two-words"
	_ = "a word"
	_ = "12 34"
)
