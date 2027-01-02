// Scratch for INFRA-9600 (INFRA-9487 Task G, TaskGC.Render83, G render), not for merge: at a commit
// with natsgrant.DispatchStaged, TestRenderG also writes this command's -staged document.
package main

import "github.com/sjawhar/envoy/natsgrant"

func init() {
	renderGExtra["real-dispatch-grant-staged.json"] = func() ([]byte, error) { return renderStaged(natsgrant.DispatchStaged()) }
}
