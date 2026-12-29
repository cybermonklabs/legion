package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

type checkReservation struct {
	AppID         int64                  `json:"app_id"`
	Placeholder   githubapp.CheckRunPost `json:"placeholder"`
	CreateStarted bool                   `json:"create_started"`
	ID            int64                  `json:"id,omitempty"`
	Verified      bool                   `json:"verified"`
}

type observedReservedCheck struct {
	AppID int64
	githubapp.CheckRunPost
}

func (c *controller) admit(request delivery.AdmittedServiceCIRequest, labels []string) (attempt, error) {
	id := attemptID(request.RunID, request.RunAttempt, request.JobID)
	reservation := c.newReservation(request, id)
	entry := attempt{
		workerRequest: workerRequest{AttemptID: id, Request: request, Labels: labels},
		Reservation:   &reservation,
	}
	return entry, c.journal.save(&entry)
}

func (c *controller) newReservation(request delivery.AdmittedServiceCIRequest, id string) checkReservation {
	identity := unavailableCheck(request)
	return checkReservation{
		AppID: c.github.reservationAppID(),
		Placeholder: githubapp.CheckRunPost{
			Name: identity.Name, HeadSHA: identity.HeadSHA, ExternalID: identity.ExternalID,
			Status: "in_progress", Title: identity.Title, Summary: "The service is processing this CI attempt.",
			Text: fmt.Sprintf(`{"attempt_id":%q}`, id),
		},
	}
}

func (c *controller) saveReservation(entry *attempt, reservation checkReservation) error {
	next := *entry
	next.Reservation = &reservation
	if err := c.journal.save(&next); err != nil {
		return err
	}
	*entry = next
	return nil
}

func (c *controller) reserveCheck(ctx context.Context, entry *attempt) error {
	reservation := *entry.Reservation
	if reservation.AppID <= 0 || reservation.AppID != c.github.reservationAppID() {
		return errors.New("the reserved check belongs to a different GitHub App")
	}
	ctx, cancel := context.WithTimeout(ctx, reportingDeadline(entry.Request).Sub(c.now()))
	defer cancel()
	if reservation.Verified && (!reservation.CreateStarted || reservation.ID <= 0) {
		return errors.New("the verified reservation has no positive check ID")
	}
	if !reservation.CreateStarted {
		existing, err := c.github.findReservation(ctx, reservation.Placeholder)
		if err != nil {
			return err
		}
		if existing != 0 {
			return errors.New("a check exists before this attempt started reserving one")
		}
		active, err := c.active(ctx, entry.Request)
		if err != nil {
			return err
		}
		if !active {
			return errors.New("the claimed CI attempt is no longer active before reserving its check")
		}
		reservation.CreateStarted = true
		if err := c.saveReservation(entry, reservation); err != nil {
			return err
		}
		id, err := c.github.createReservation(ctx, reservation.Placeholder)
		if err != nil {
			return err
		}
		if id <= 0 {
			return errors.New("GitHub did not provide a positive check ID for the reservation")
		}
		reservation.ID = id
		if err := c.saveReservation(entry, reservation); err != nil {
			return err
		}
	}
	id, err := c.github.findReservation(ctx, reservation.Placeholder)
	if err != nil {
		return err
	}
	if id <= 0 {
		return errors.New("check creation is uncertain; waiting for the reserved check to appear")
	}
	if reservation.ID != 0 && reservation.ID != id {
		return errors.New("the reserved check listing differs from the check ID returned by GitHub")
	}
	observed, err := c.github.readReservedCheck(ctx, id)
	if err != nil {
		return err
	}
	if observed.AppID != reservation.AppID || observed.CheckRunPost != reservation.Placeholder {
		return errors.New("the reserved check readback differs from the expected placeholder")
	}
	if reservation.Verified {
		return nil
	}
	reservation.ID, reservation.Verified = id, true
	return c.saveReservation(entry, reservation)
}

func (c *controller) finishReservedCheck(ctx context.Context, entry *attempt) error {
	reservation := entry.Reservation
	if !reservation.CreateStarted || !reservation.Verified || reservation.ID <= 0 ||
		reservation.AppID <= 0 || reservation.AppID != c.github.reservationAppID() {
		return errors.New("the retained verdict has no verified reservation for this GitHub App")
	}
	verdict, placeholder := *entry.Receipt, reservation.Placeholder
	if verdict.Name != placeholder.Name || verdict.HeadSHA != placeholder.HeadSHA || verdict.ExternalID != placeholder.ExternalID ||
		verdict.Title == "" || verdict.Summary == "" || verdict.Conclusion == "" || (verdict.Status != "" && verdict.Status != "completed") {
		return errors.New("the retained verdict differs from the reserved check identity or is incomplete")
	}
	if entry.CheckID != 0 {
		if entry.CheckID != reservation.ID {
			return errors.New("the completed check ID differs from the verified reservation")
		}
		return c.finishCustody(ctx, entry)
	}
	verdict.Status = "completed"
	wanted := observedReservedCheck{AppID: reservation.AppID, CheckRunPost: verdict}
	expected := observedReservedCheck{AppID: reservation.AppID, CheckRunPost: placeholder}
	observed, err := c.github.readReservedCheck(ctx, reservation.ID)
	if err != nil || (observed != wanted && observed != expected) {
		if err == nil {
			err = errors.New("the reserved check differs from both the expected placeholder and the retained verdict")
		}
		if entry.Request.IsRequiredPackageCI() && !c.withinReportingWindow(entry.Request) {
			return errors.Join(err, c.finishCustody(ctx, entry))
		}
		return err
	}
	if observed != wanted {
		if entry.Done {
			return nil
		}
		if entry.PublishStarted {
			if !c.withinReportingWindow(entry.Request) {
				return c.finishCustody(ctx, entry)
			}
			return nil
		}
		active, err := c.active(ctx, entry.Request)
		if err != nil {
			return err
		}
		if !active {
			return c.finishCustody(ctx, entry)
		}
		next := *entry
		next.PublishStarted = true
		if err := c.journal.save(&next); err != nil {
			return err
		}
		*entry = next
		patchContext, cancel := context.WithTimeout(ctx, reportingDeadline(entry.Request).Sub(c.now()))
		patchErr := c.github.completeReservation(patchContext, reservation.ID, verdict)
		cancel()
		observed, err = c.github.readReservedCheck(ctx, reservation.ID)
		if err != nil {
			return errors.Join(patchErr, err)
		}
		if observed != wanted {
			return errors.Join(patchErr, errors.New("the completed check has not been read back with the retained verdict"))
		}
	}
	next := *entry
	next.CheckID = reservation.ID
	if err := c.journal.save(&next); err != nil {
		return err
	}
	*entry = next
	return c.finishCustody(ctx, entry)
}

func (g githubBoundary) reservationAppID() int64 { return g.appID }

func (g githubBoundary) findReservation(ctx context.Context, wanted githubapp.CheckRunPost) (int64, error) {
	token, err := g.client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return 0, err
	}
	checks, err := g.client.CheckRunsAtComplete(ctx, token, owner, repo, wanted.HeadSHA, wanted.Name)
	if err != nil {
		return 0, err
	}
	var found int64
	for _, check := range checks {
		if check.ExternalID != wanted.ExternalID {
			continue
		}
		if check.AppID <= 0 {
			return 0, errors.New("a check with the reservation's external ID has no positive GitHub App ID")
		}
		if check.AppID != g.appID {
			continue
		}
		if found != 0 || check.Status != wanted.Status || check.Conclusion != "" {
			return 0, errors.New("the GitHub App returned conflicting checks for this reservation")
		}
		found = check.ID
	}
	return found, nil
}

func (g githubBoundary) readReservedCheck(ctx context.Context, id int64) (observedReservedCheck, error) {
	if id <= 0 {
		return observedReservedCheck{}, errors.New("cannot verify a check without a positive ID")
	}
	token, err := g.client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return observedReservedCheck{}, err
	}
	body, status, err := g.client.CheckRunJSON(githubapp.Unconditional(ctx), token, owner, repo, id)
	if err != nil {
		return observedReservedCheck{}, err
	}
	if status != http.StatusOK {
		return observedReservedCheck{}, fmt.Errorf("read back the reserved check: HTTP %d", status)
	}
	var check struct {
		ID         int64           `json:"id"`
		Name       string          `json:"name"`
		Head       string          `json:"head_sha"`
		ExternalID string          `json:"external_id"`
		Status     string          `json:"status"`
		Conclusion json.RawMessage `json:"conclusion"`
		App        struct {
			ID int64 `json:"id"`
		} `json:"app"`
		Output struct {
			Title   string          `json:"title"`
			Summary string          `json:"summary"`
			Text    json.RawMessage `json:"text"`
		} `json:"output"`
	}
	var conclusion, text string
	if err := json.Unmarshal(body, &check); err != nil || check.ID != id || check.App.ID <= 0 ||
		json.Unmarshal(check.Conclusion, &conclusion) != nil || json.Unmarshal(check.Output.Text, &text) != nil {
		return observedReservedCheck{}, errors.New("GitHub did not return the requested check with complete identity and output")
	}
	return observedReservedCheck{AppID: check.App.ID, CheckRunPost: githubapp.CheckRunPost{
		Name: check.Name, HeadSHA: check.Head, ExternalID: check.ExternalID, Status: check.Status, Conclusion: conclusion,
		Title: check.Output.Title, Summary: check.Output.Summary, Text: text,
	}}, nil
}

func (g githubBoundary) createReservation(ctx context.Context, placeholder githubapp.CheckRunPost) (int64, error) {
	token, err := g.client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return 0, err
	}
	return g.client.CreateCheckRunOnce(ctx, token, owner, repo, placeholder)
}

func (g githubBoundary) completeReservation(ctx context.Context, id int64, verdict githubapp.CheckRunPost) error {
	token, err := g.client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return err
	}
	return g.client.CompleteCheckRunWithText(ctx, token, owner, repo, id, verdict)
}
