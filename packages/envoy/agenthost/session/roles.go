package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

var _ abi.Registrar = (*Registrar)(nil)

// Role asks for one role, confirms it on disk and gives the earlier role back.
func (r *Registrar) Role(ctx context.Context, want string) (abi.RoleAnswer, error) {
	name, err := contracts.RoleClaimOf(want)
	if err != nil || !contracts.ValidRoleName(name.Role) {
		return abi.RoleAnswer{}, invalid(fmt.Sprintf("%q is not a role name", want))
	}
	if err := r.lock(ctx); err != nil {
		return abi.RoleAnswer{}, err
	}
	defer r.unlock()
	if !r.active() {
		return abi.RoleAnswer{}, noSession()
	}
	if r.fixedRole != "" && name.Key != r.fixedRole {
		return abi.RoleAnswer{}, &agentsocket.Error{Code: "role_fixed", Detail: "Legion gave this agent the role " + r.fixedRole + ", and it stays"}
	}
	if !r.config.Inbound.Connected() {
		return abi.RoleAnswer{}, unavailable("Envoy does not answer")
	}
	answer := abi.RoleAnswer{Role: name.Key, Warnings: []string{}}
	if r.role == name.Key {
		return answer, nil
	}

	before := slices.Clone(r.left)
	previous := r.held
	next := roleRecord{Role: name.Key, Session: r.registration.SessionID, Instance: r.registration.ClientInstanceID}
	potential := next.left()
	potential.Until = time.Now().Add(5 * time.Minute).UnixMilli()
	pending := queueLeft(before, potential)
	if previous.Role != "" && previous.Role != next.Role {
		pending = queueLeft(pending, previous.left())
	}
	if err := r.saveLeft(pending); err != nil {
		return abi.RoleAnswer{}, err
	}

	claim, uncertain, err := r.claim(ctx, next, false, "")
	if err != nil {
		if uncertain {
			r.Refresh()
		} else if saveErr := r.saveLeft(before); saveErr != nil {
			return abi.RoleAnswer{}, errors.Join(err, saveErr)
		}
		return abi.RoleAnswer{}, err
	}
	next.Epoch = claim.HolderEpoch
	if err := r.saveRole(next); err != nil {
		r.Refresh()
		return abi.RoleAnswer{}, err
	}
	r.role = name.Key
	r.addRoleTopic(name.Key)
	answer.Warnings = append(answer.Warnings, claim.Warnings...)
	released, err := r.releaseRoles(ctx)
	if previous.Role != "" && previous.Role != next.Role {
		if slices.Contains(released, previous.Role) {
			answer.Released = previous.Role
		} else {
			answer.Warnings = append(answer.Warnings, "the role "+previous.Role+" goes back as soon as Envoy answers")
		}
	}
	if err != nil {
		r.Refresh()
	}
	return answer, nil
}

func (r *Registrar) claim(ctx context.Context, role roleRecord, soft bool, previous string) (listenerwire.RoleSetResponse, bool, error) {
	body := listenerwire.RoleSetRequest{SessionID: role.Session, Role: role.Role, ClientInstanceID: role.Instance, Soft: soft, PreviousSessionID: previous}
	result, err := r.config.Caller.SetRole(ctx, body)
	if err == nil {
		return result.Value, false, nil
	}
	var failure *listenerclient.Error
	uncertain := errors.As(err, &failure) && (failure.Applied == listenerclient.AppliedUnknown || failure.Applied == listenerclient.AppliedAnswerLost)
	if !uncertain || ctx.Err() != nil {
		return result.Value, uncertain, roleError(result.Status, result.Raw, failure, err)
	}

	body.IfHolderSessionID, _ = json.Marshal(role.Session)
	var answer listenerwire.RoleSetResponse
	status, err := r.call(ctx, http.MethodPost, "/v1/roles/set-if-holder", body, &answer)
	if status == http.StatusMethodNotAllowed {
		body.IfHolderSessionID = nil
		result, err = r.config.Caller.SetRole(ctx, body)
		if err != nil {
			err = roleError(result.Status, result.Raw, nil, err)
		}
		return result.Value, err != nil, err
	}
	if err == nil {
		return answer, false, nil
	}
	var refused *listenerclient.Refusal
	if errors.As(err, &refused) {
		return answer, true, roleError(status, refused.Body, nil, err)
	}
	return answer, true, roleError(status, nil, nil, err)
}

func roleError(status int, raw []byte, typed *listenerclient.Error, failure error) error {
	var wire listenerwire.RoleRefusal
	_ = json.Unmarshal(raw, &wire)
	text := wire.Error
	if typed != nil {
		text = typed.Detail
	}
	if text == "" {
		text = failure.Error()
	}
	switch status {
	case http.StatusBadRequest:
		return invalid(text)
	case http.StatusForbidden:
		return &agentsocket.Error{Code: "refused", Detail: text}
	case http.StatusConflict:
		return &agentsocket.Error{Code: "role_held", Detail: text}
	default:
		return unavailable("Envoy does not answer: " + text)
	}
}

func (r *Registrar) keepRole(ctx context.Context) error {
	_, leaveErr := r.releaseRoles(ctx)
	name := r.fixedRole
	if name == "" {
		name = r.held.Role
	}
	if name == "" {
		return leaveErr
	}

	current, err := r.config.Caller.Role(ctx, name)
	if err != nil {
		return errors.Join(leaveErr, err)
	}
	wanted := roleRecord{Role: name, Session: r.registration.SessionID, Instance: r.registration.ClientInstanceID}
	if current.Holder != nil && owns(wanted, current.Holder) {
		wanted.Epoch = current.Holder.HolderEpoch
		return errors.Join(leaveErr, r.confirmRole(wanted))
	}

	claim, _, err := r.claim(ctx, wanted, true, r.held.Session)
	if err == nil {
		wanted.Epoch = claim.HolderEpoch
		return errors.Join(leaveErr, r.confirmRole(wanted))
	}
	var fault *agentsocket.Error
	if !errors.As(err, &fault) || (fault.Code != "role_held" && fault.Code != "refused") {
		return errors.Join(leaveErr, err)
	}
	latest, readErr := r.config.Caller.Role(ctx, name)
	if readErr != nil {
		return errors.Join(leaveErr, readErr)
	}
	if latest.Holder != nil && owns(wanted, latest.Holder) {
		wanted.Epoch = latest.Holder.HolderEpoch
		return errors.Join(leaveErr, r.confirmRole(wanted))
	}
	r.role = ""
	if r.config.RoleEnded != nil {
		r.config.RoleEnded(name)
	}
	r.last.Topics = without(r.last.Topics, []string{contracts.RoleTopic(name)})
	if r.fixedRole != "" || latest.Holder != nil && latest.Holder.Holder == wanted.Session || fault.Code == "role_held" && latest.Holder == nil {
		return errors.Join(leaveErr, err)
	}
	return errors.Join(leaveErr, r.saveRole(roleRecord{}))
}

func owns(role roleRecord, holder *listenerwire.RoleHolder) bool {
	return holder.Holder == role.Session && (holder.ClientInstanceID == "" || holder.ClientInstanceID == role.Instance) && !holder.HandedBack
}

func (r *Registrar) confirmRole(role roleRecord) error {
	if r.held != role {
		if err := r.saveRole(role); err != nil {
			return err
		}
	}
	r.role = role.Role
	r.addRoleTopic(role.Role)
	return nil
}

func (r *Registrar) addRoleTopic(role string) {
	topic := contracts.RoleTopic(role)
	if !slices.Contains(r.last.Topics, topic) {
		r.last.Topics = append(slices.Clone(r.last.Topics), topic)
	}
}

func queueLeft(list []leftRole, item leftRole) []leftRole {
	next := slices.Clone(list)
	for i := range next {
		if next[i].Role == item.Role && next[i].Session == item.Session && next[i].Instance == item.Instance {
			if next[i].Until != 0 || item.Until == 0 {
				next[i] = item
			}
			return next
		}
	}
	return append(next, item)
}

func (r *Registrar) releaseRoles(ctx context.Context) (released []string, err error) {
	if len(r.left) == 0 {
		return nil, nil
	}
	var keep []leftRole
	for _, one := range r.left {
		if one.Role == r.held.Role && one.Session == r.held.Session && one.Instance == r.held.Instance {
			continue
		}
		done, failure := r.releaseRole(ctx, one)
		if !done {
			keep = append(keep, one)
			err = errors.Join(err, failure)
			continue
		}
		released = append(released, one.Role)
		r.last.Topics = without(r.last.Topics, []string{contracts.RoleTopic(one.Role)})
	}
	if len(keep) != len(r.left) {
		err = errors.Join(err, r.saveLeft(keep))
	}
	return released, err
}

func (r *Registrar) releaseRole(ctx context.Context, one leftRole) (bool, error) {
	if one.Until != 0 && time.Now().UnixMilli() >= one.Until {
		return true, nil
	}
	if one.Until != 0 {
		lookup, err := r.config.Caller.Role(ctx, one.Role)
		if err != nil {
			return false, err
		}
		if lookup.Holder == nil || !owns(roleRecord{Session: one.Session, Instance: one.Instance}, lookup.Holder) {
			return false, nil
		}
		one.Epoch = lookup.Holder.HolderEpoch
	}
	body := listenerwire.UnsubscribeRequest{SessionID: one.Session, ClientInstanceID: one.Instance, Topics: []string{contracts.RoleTopic(one.Role)}}
	if one.Epoch != 0 {
		body.HolderEpochs = map[string]uint64{one.Role: one.Epoch}
	}
	if _, err := r.config.Caller.Unsubscribe(ctx, body); err != nil {
		return false, err
	}
	return true, nil
}
