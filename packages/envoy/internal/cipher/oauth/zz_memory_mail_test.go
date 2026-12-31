package oauth_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

func TestMemoryMailAfterALoss(t *testing.T) {
	t.Parallel()
	for name, loss := range map[string]wire.AccessLoss{
		"the project":    {Person: person, Project: project},
		"limited":        {Person: person, Limited: true},
		"turned private": {Project: project},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
			f := newExchangeFixture(t, d.configure)
			d.keepsIn(f.fixture)
			f.registers(t, account, "mail-pod", "mail-session")
			token := f.exchanged(t, exchangeForm(f.podToken(t, "mail-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "mail-session"), newKey(t))
			ctx := oauth.WithMailProjects(t.Context())
			before, err := f.provider.IntrospectAs(ctx, token, testReader)
			if err != nil || !before.Active || !slices.Equal(before.Projects, []string{project}) {
				t.Fatalf("before = %+v, %v", before, err)
			}
			d.standIn.SetRow(project, privateFor())
			if loss.Limited {
				d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
			}
			f.loses(t, loss)
			after, err := f.provider.IntrospectAs(ctx, token, testReader)
			if err != nil || after.Active {
				t.Fatalf("after = %+v, %v; want it ended", after, err)
			}
		})
	}
}
