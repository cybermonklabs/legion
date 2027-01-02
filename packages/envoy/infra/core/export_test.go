package core

import "github.com/cybermonklabs/legion/packages/envoy/natslayout"

// The render's unexported steps, for the external tests: Render with the declaration's inputs from
// a source a test gives, renderStep with inputs a test builds, renderLayout with a layout a test
// mutates, and with a verifier a test stands in, and the render's check of a text it wrote, with
// the inputs it takes beside the text, their builder, and the refusal it returns.
var (
	RenderFrom       = Authorization.renderFrom
	RenderStep       = renderStep
	RenderLayout     = renderLayout
	JudgedLayout     = judgedLayout
	DeliveryRefusal  = deliveryRefusal
	DeliveryInputsOf = deliveryInputs
)

type (
	DeliveryInputs = checkInputs
	DeliveryFault  = deliveryFault
)

// UnverifiedRender is a's render of l with header as Render writes it, the held render's grants
// and marker with Held, with neither the verifier nor the render's check run: the text a live test
// starts its server from, so a mutated declaration reaches the server, where the test's canary
// catches it, never a refusal.
func UnverifiedRender(a Authorization, header []string, l natslayout.Layout) (string, error) {
	a, err := a.validated()
	if err != nil {
		return "", err
	}
	a, err = a.withHeldGrants()
	if err != nil {
		return "", err
	}
	if err := checkHeader(header); err != nil {
		return "", err
	}
	a.Layout = l.Step
	return a.headerText(header) + a.layoutText(l), nil
}
