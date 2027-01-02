package actorrequests

import (
	"context"
	"errors"

	authn "k8s.io/api/authentication/v1"
	authz "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	authnclient "k8s.io/client-go/kubernetes/typed/authentication/v1"
	authzclient "k8s.io/client-go/kubernetes/typed/authorization/v1"
)

// The attributes of the two reviews, as agent-infra's shared/sessions names them (ActorReviews):
// each review is in the namespace ControlNamespace, of the group Group, with the actor's atespace
// as its resource name.
const (
	ControlNamespace  = "agent-session-control"
	Group             = "actors.authorization.theorem.dev"
	SessionsResource  = "sessions"
	OperatorsResource = "operators"
	OperateVerb       = "operate"
)

// Reviews are the attributes of an op's two reviews for an actor in atespace: the op's verb on
// sessions, and operate on operators, which alone makes the caller an operator.
func Reviews(op Op, atespace string) (request, operator authz.ResourceAttributes) {
	review := func(verb, resource string) authz.ResourceAttributes {
		return authz.ResourceAttributes{Namespace: ControlNamespace, Group: Group, Resource: resource, Verb: verb, Name: atespace}
	}
	return review(string(op), SessionsResource), review(OperateVerb, OperatorsResource)
}

// KubernetesCaller authenticates a bearer with a TokenReview, and its Caller's Review asks the two
// SubjectAccessReviews of Reviews for the user the TokenReview names, on the cluster that holds the
// Roles of agent-session-control.
func KubernetesCaller(tokens authnclient.TokenReviewInterface, access authzclient.SubjectAccessReviewInterface) Authenticator {
	return func(ctx context.Context, token string, op Op) (Caller, error) {
		review, err := tokens.Create(ctx, &authn.TokenReview{Spec: authn.TokenReviewSpec{Token: token}}, metav1.CreateOptions{})
		if err != nil {
			return Caller{}, err
		}
		user := review.Status.User
		if !review.Status.Authenticated || review.Status.Error != "" || user.Username == "" {
			return Caller{}, ErrDenied
		}
		extra := make(map[string]authz.ExtraValue, len(user.Extra))
		for k, v := range user.Extra {
			extra[k] = authz.ExtraValue(v)
		}
		allowed := func(ctx context.Context, attributes authz.ResourceAttributes) (bool, error) {
			decision, err := access.Create(ctx, &authz.SubjectAccessReview{Spec: authz.SubjectAccessReviewSpec{
				User: user.Username, UID: user.UID, Groups: user.Groups, Extra: extra, ResourceAttributes: &attributes,
			}}, metav1.CreateOptions{})
			if err != nil {
				return false, err
			}
			if decision.Status.EvaluationError != "" {
				return false, errors.New("owner request authorization could not be evaluated: " + decision.Status.EvaluationError)
			}
			return decision.Status.Allowed && !decision.Status.Denied, nil
		}
		return Caller{Username: user.Username, Review: func(ctx context.Context, atespace string) (mayCall, operator bool, err error) {
			request, operators := Reviews(op, atespace)
			if mayCall, err = allowed(ctx, request); err != nil {
				return false, false, err
			}
			if operator, err = allowed(ctx, operators); err != nil {
				return false, false, err
			}
			return mayCall, operator, nil
		}}, nil
	}
}
