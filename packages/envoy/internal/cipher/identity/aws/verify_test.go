package aws_test

import (
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnSTSTokenNamesTheRoleOfItsPrincipal(t *testing.T) {
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "sts-key")
	keys, err := oidc.NewKeys(testwait.Context(t), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatal(err)
	}
	verifier := aws.New(aws.Config{Issuer: issuer.URL(), Keys: keys, NATSAudience: "envoy-nats"}).CallerVerifier([]string{"envoy-nats"})
	if verifier.Kind() != aws.Kind || !verifier.TakesIssuer(issuer.URL()) || verifier.TakesIssuer(issuer.URL()+"/") {
		t.Fatalf("CallerVerifier = kind %q, takes the issuer %t and its URL with a trailing / %t; want aws, the issuer, and that spelling alone",
			verifier.Kind(), verifier.TakesIssuer(issuer.URL()), verifier.TakesIssuer(issuer.URL()+"/"))
	}
	issued := time.Now().Add(-time.Minute).Truncate(time.Second)
	token := func(subject string, change func(map[string]any)) string {
		claims := issuer.Claims(subject, "envoy-nats")
		claims["iat"] = issued.Unix()
		maps.Copy(claims, stsClaims(contractRole))
		change(claims)
		return issuer.Mint(t, key, claims)
	}

	caller, err := verifier.VerifyCaller(t.Context(), token("ada@example.com", func(map[string]any) {}))
	if err != nil || caller.Account != (identity.Account{Kind: aws.Kind, Address: contractRole}) || caller.Subject != "ada@example.com" || !caller.IssuedAt.Equal(issued) {
		t.Errorf("VerifyCaller(a token whose sub is another subject than its principal) = %+v, %v; want the principal's role as the account, the sub as the subject and the iat", caller, err)
	}

	principal := func(value any) func(map[string]any) {
		return func(claims map[string]any) {
			claims["https://sts.amazonaws.com/"].(map[string]any)["principal_id"] = value
		}
	}
	for name, change := range map[string]func(map[string]any){
		"an assumed-role session":  principal("arn:aws:sts::111122223333:assumed-role/example-role/example-session"),
		"an IAM user":              principal("arn:aws:iam::111122223333:user/example-user"),
		"another service's ARN":    principal("arn:aws:lambda:us-east-1:111122223333:function:example-function"),
		"another partition's role": principal("arn:aws-cn:iam::111122223333:role/example-role"),
		"a short account id":       principal("arn:aws:iam::1111:role/example-role"),
		"a role named with an =":   principal("arn:aws:iam::111122223333:role/example=role"),
		"a number":                 principal(111122223333),
		"no principal_id": func(claims map[string]any) {
			delete(claims["https://sts.amazonaws.com/"].(map[string]any), "principal_id")
		},
		"no STS claims at all": func(claims map[string]any) { delete(claims, "https://sts.amazonaws.com/") },
		"a role in sub alone": func(claims map[string]any) {
			delete(claims, "https://sts.amazonaws.com/")
			claims["sub"] = contractRole
		},
		"an STS claim of no object": func(claims map[string]any) { claims["https://sts.amazonaws.com/"] = contractRole },
	} {
		_, err := verifier.VerifyCaller(t.Context(), token(contractRole, change))
		var none *identity.NoAccountError
		if !errors.As(err, &none) || none.Brief == "" {
			t.Errorf("VerifyCaller(a token whose principal is %s) = %v, want it refused as naming no role", name, err)
		}
	}
}
