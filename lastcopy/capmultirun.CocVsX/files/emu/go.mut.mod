module emu

go 1.27

require (
	github.com/bazelbuild/rules_go v0.0.0
	github.com/sjawhar/envoy v0.0.0
)

replace github.com/bazelbuild/rules_go => ../rg-mut

replace github.com/sjawhar/envoy => ../envoymin
