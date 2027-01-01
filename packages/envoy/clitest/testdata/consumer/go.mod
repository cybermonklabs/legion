module example.com/clitestconsumer

go 1.27.5

require github.com/sjawhar/envoy v0.0.0

require (
	github.com/rogpeppe/go-internal v1.16.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
)

replace github.com/sjawhar/envoy => ../../..
