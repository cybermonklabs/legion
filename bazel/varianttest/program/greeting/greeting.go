package greeting

import "embed"

//go:embed migrations
var files embed.FS

func Text() string {
	text, err := files.ReadFile("migrations/0001_init.up.sql")
	if err != nil {
		panic(err)
	}
	return string(text)
}
