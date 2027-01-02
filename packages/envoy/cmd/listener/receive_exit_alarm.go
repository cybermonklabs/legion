package main

func (r *durableReceiver) terminate(durableErr error, terminate func()) {
	defer terminate()
	report := r.report()
	if !report.Deliverer {
		return
	}
	up := r.receiveUp()
	if report.State == receiveActive && report.SubscriptionValid && up &&
		(report.NoLease || report.Lease.Holding) && report.FailingReason == "" && durableErr == nil {
		return
	}
	reason, waited := report.FailingReason, report.Failing
	if reason == "" {
		reason, waited = report.Lease.FailingReason, report.Lease.Failing
	}
	if reason == "" {
		switch {
		case durableErr != nil:
			reason = durableErr.Error()
		case !up:
			reason = "the receive connection is unavailable"
		case report.State == receiveAwaitingBinding:
			reason = "another subscriber holds the durable's push binding"
		case !report.NoLease && !report.Lease.Holding:
			reason = "no pod holds the delivery lease"
		case report.State == receiveActive:
			reason = "the durable subscription is inactive"
		case report.State == receivePreparing:
			reason = "the durable is not prepared"
		default:
			reason = "this pod is not receiving from the durable"
		}
	}
	r.alarm(reason, waited)
}
