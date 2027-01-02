package supervise

func RenderR27RetainedPhaseDelivery(delivery Delivery, worker Claim) string {
	text, _ := delivery.message(worker, false)
	return text
}
