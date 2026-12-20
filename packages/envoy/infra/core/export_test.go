package core

import "github.com/sjawhar/envoy/natslayout"

// The render's unexported steps, for the external tests: renderStep with inputs a test builds,
// renderLayout with a layout a test mutates, and the render's check of a text it wrote.
var (
	RenderStep      = renderStep
	RenderLayout    = renderLayout
	DeliveryRefusal = deliveryRefusal
)

// UnverifiedRender is a's render of l with header as Render writes it, with neither the verifier
// nor the render's check run: the text a live test starts its server from, so a mutated
// declaration reaches the server, where the test's canary catches it, never a refusal.
func UnverifiedRender(a Authorization, header []string, l natslayout.Layout) (string, error) {
	if err := a.Validate(); err != nil {
		return "", err
	}
	if err := checkHeader(header); err != nil {
		return "", err
	}
	a.Layout = l.Step
	return headerText(header) + a.layoutText(l), nil
}
