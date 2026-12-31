//go:build natslive

package stores

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestARecordIsReadBesideAServerThatKnowsNoLeader(t *testing.T) {
	t.Parallel()
	cluster, admin, _ := recordsCluster(t)
	_, err := kvpublish.Update(testnats.Context(t), admin, recordsSubject+"session.ses_a", []byte(`{"v":1}`), 0)
	require.NoError(t, err)
	requireReadsBesideTheMember(t, testnats.StartLeaderlessMember(t, cluster.URLs()[0], recordsStream))
}
