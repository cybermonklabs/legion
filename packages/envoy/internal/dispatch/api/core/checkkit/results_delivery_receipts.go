package checkkit

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func (input CheckResultInput) refuseIncompleteDeliveryReceipts() error {
	if len(input.Deliveries) == 0 && len(input.CaseReceipts) == 0 {
		return nil
	}
	if input.Verdict != "pass" || len(input.Deliveries) == 0 {
		return core.InputErrorf("deliveries", apicode.ResultInput, "case receipts require a passing result and its claimed deliveries")
	}
	claimed := make(map[displaymodel.CheckDeliverySubject]bool, len(input.Deliveries))
	for _, subject := range input.Deliveries {
		subject = normalizedDeliverySubject(subject)
		if subject.Repository == "" || subject.PullRequest <= 0 || !commitid.Valid(subject.MergeCommit) {
			return core.InputErrorf("deliveries", apicode.ResultInput, "each delivery names a repository, pull request and protected merge commit")
		}
		if _, exists := claimed[subject]; exists {
			return core.InputErrorf("deliveries", apicode.ResultInput, "delivery %s#%d is listed twice", subject.Repository, subject.PullRequest)
		}
		claimed[subject] = false
	}
	cases := make(map[string]bool, len(input.CaseReceipts))
	for _, receipt := range input.CaseReceipts {
		subject := normalizedDeliverySubject(receipt.Delivery)
		_, belongs := claimed[subject]
		name := strings.TrimSpace(receipt.Case)
		if !belongs || name == "" || cases[name] || receipt.Commit != input.Commit || receipt.Verdict != "pass" {
			return core.InputErrorf("case_receipts", apicode.ResultInput, "every case receipt must name a distinct passing case for a claimed delivery on the tested commit")
		}
		claimed[subject], cases[name] = true, true
	}
	for _, subject := range input.Deliveries {
		if !claimed[normalizedDeliverySubject(subject)] {
			return core.InputErrorf("case_receipts", apicode.ResultInput, "missing a passing case receipt for delivery %s#%d at %s", subject.Repository, subject.PullRequest, subject.MergeCommit)
		}
	}
	return nil
}

func RefuseUnapprovedDeliveryCases(input CheckResultInput, approved string) error {
	required := make(map[string]string)
	single := ""
	if len(input.Deliveries) == 1 {
		subject := input.Deliveries[0]
		single = fmt.Sprintf("%s#%d", strings.ToLower(subject.Repository), subject.PullRequest)
	}
	for entry := range strings.SplitSeq(approved, "\n") {
		pair := strings.Fields(entry)
		if len(pair) != 2 {
			return core.InputErrorf("case_receipts", apicode.ResultInput, "the approved check needs Joint delivery case paragraphs naming a repository, pull request, package and test")
		}
		delivery, name := strings.ToLower(pair[0]), pair[1]
		if single != "" && delivery != single {
			continue
		}
		if _, repeated := required[name]; repeated {
			return core.InputErrorf("case_receipts", apicode.ResultInput, "the approved check names case %s twice", name)
		}
		required[name] = delivery
	}
	for _, receipt := range input.CaseReceipts {
		delivery := fmt.Sprintf("%s#%d", strings.ToLower(receipt.Delivery.Repository), receipt.Delivery.PullRequest)
		if required[receipt.Case] != delivery {
			return core.InputErrorf("case_receipts", apicode.ResultInput, "the approved check does not require case %s for %s", receipt.Case, delivery)
		}
		delete(required, receipt.Case)
	}
	if len(required) != 0 {
		return core.InputErrorf("case_receipts", apicode.ResultInput, "the result is missing a required case from the approved check")
	}
	return nil
}

func normalizedDeliverySubject(subject displaymodel.CheckDeliverySubject) displaymodel.CheckDeliverySubject {
	subject.Repository = strings.ToLower(subject.Repository)
	return subject
}

func SameCheckDelivery(a, b displaymodel.CheckDeliverySubject) bool {
	return normalizedDeliverySubject(a) == normalizedDeliverySubject(b)
}

func ResultNamesDelivery(result displaymodel.CheckResult, subject displaymodel.CheckDeliverySubject) bool {
	return len(result.CaseReceipts) == 0 || slices.ContainsFunc(result.CaseReceipts, func(receipt displaymodel.CheckCaseReceipt) bool {
		return receipt.Commit == result.CommitSHA && receipt.Verdict == "pass" && SameCheckDelivery(receipt.Delivery, subject)
	})
}
