package main

import (
	"os"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func main() {
	testing.Main(regexp.MatchString, []testing.InternalTest{{
		Name: "TheBrokerTemplateIsOnTheServer",
		F: func(t *testing.T) {
			if os.Getenv(storetest.DatabaseURLEnv) == "" {
				t.Fatalf("%s names no server, so no template would be made", storetest.DatabaseURLEnv)
			}
			storetest.URL(t)
		},
	}}, nil, nil)
}
