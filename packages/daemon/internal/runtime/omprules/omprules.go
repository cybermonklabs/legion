package omprules

import "embed"

//go:embed rules/*.md
var rules embed.FS

const Dir = "omp-rules"

func Files() map[string]string {
	entries, err := rules.ReadDir("rules")
	if err != nil {
		panic(err)
	}
	files := make(map[string]string, len(entries))
	for _, entry := range entries {
		content, err := rules.ReadFile("rules/" + entry.Name())
		if err != nil {
			panic(err)
		}
		files[Dir+"/rules/"+entry.Name()] = string(content)
	}
	return files
}
