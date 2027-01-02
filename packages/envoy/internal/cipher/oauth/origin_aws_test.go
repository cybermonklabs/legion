package oauth

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

func TestTheOriginOfAnAWSExchangeIncludesTheRoleAndItsIssueTime(t *testing.T) {
	t.Parallel()
	const role = "arn:aws:iam::123456789012:role/workloads/runner"
	ended := time.Now().Truncate(time.Second).Add(-time.Minute)
	end := serviceends.End{Kind: serviceends.KindAccount, Record: role}
	p := new(Provider)
	for _, tc := range []struct {
		name    string
		issued  time.Time
		refused bool
	}{
		{"before the end", ended.Add(-time.Second), true},
		{"after the end", ended.Add(time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origin, err := p.platformOrigin(oauthwire.SubjectTokenTypeAWS, map[string]any{
				"sub": role, "iat": tc.issued.Unix(), "exp": tc.issued.Add(10 * time.Minute).Unix(),
				"https://sts.amazonaws.com/": map[string]any{"aws_account": "123456789012", "principal_id": role},
			})
			if err != nil {
				t.Fatalf("the verified AWS role token has no exchange origin: %v", err)
			}
			if got := origin.Platform(); got.Account != role || !got.Issued.Equal(tc.issued) || end.Takes(ended, got) != tc.refused {
				t.Fatalf("origin = %+v, want the full role ARN and issue time %s with refused=%t", got, tc.issued, tc.refused)
			}
		})
	}
}
