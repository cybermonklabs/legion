// Command prebuilt makes the broker's test template on the Postgres server
// BROKER_TEST_DATABASE_URL names, as the first test that asks for it would: it runs storetest.URL
// as the one test of a testing.Main. //bazel/postgres:broker_template_cluster runs it in a build
// step, so a server started on that cluster already holds the template, and a test binary there
// finds it rather than build it.
//
// storetest hands its template out only to a test. An exported build of storetest's own would
// change the library that every broker test links, and so the inputs of every one of those tests,
// where only a target that names the prebuilt server reads the result.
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
