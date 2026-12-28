package main

import (
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
)

// compareOpenAPIDocuments prints each difference between the document in the file base and the one
// in the file that head names, or this build's own of the same version where it names none. It exits
// 1 on a difference, and 2 where it could not compare.
func compareOpenAPIDocuments(base string, head []string, stdout, stderr io.Writer) int {
	refuse := func(err error) int {
		fmt.Fprintf(stderr, "openapi: %v\n", err)
		return 2
	}
	before, err := os.ReadFile(base)
	if err != nil {
		return refuse(err)
	}
	var after []byte
	if len(head) == 1 {
		after, err = os.ReadFile(head[0])
	} else {
		after, err = renderedLike(before)
	}
	if err != nil {
		return refuse(err)
	}
	differences, err := humadoc.Against(before, after, humadoc.Places())
	if err != nil {
		return refuse(err)
	}
	for _, difference := range differences {
		fmt.Fprintln(stdout, difference)
	}
	if len(differences) > 0 {
		fmt.Fprintf(stderr, "openapi: %d differences from %s\n", len(differences), base)
		return 1
	}
	fmt.Fprintf(stdout, "No difference from %s.\n", base)
	return 0
}

// renderedLike is this build's document of the version that base states.
func renderedLike(base []byte) ([]byte, error) {
	version, err := humadoc.DocumentVersion(base)
	if err != nil {
		return nil, fmt.Errorf("the base document: %w", err)
	}
	files, err := app.RenderOpenAPI()
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if file.Version == version {
			return file.Bytes, nil
		}
	}
	return nil, fmt.Errorf("this build renders no document of version %d", version)
}
