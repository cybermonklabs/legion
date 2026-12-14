package core

import "testing"

func TestNoticeSubjectsDistinguishProducers(t *testing.T) {
	t.Parallel()
	workflow := WorkflowNoticeSubject("LEG-7", "a")
	delivery := DeliveryNoticeSubject("LEG-7", "a")
	if workflow != "workflow:LEG-7/a" {
		t.Errorf("workflow subject = %q", workflow)
	}
	if delivery != "delivery:LEG-7/a" {
		t.Errorf("delivery subject = %q", delivery)
	}
	if workflow == delivery {
		t.Errorf("workflow and delivery subjects collide: %q", workflow)
	}
}
