func TestNoMoveDirectAndTheLeaderOfAStoreStops(t *testing.T) {
	t.Parallel()
	p := startHubOn(t, roles.GroupListener, hubServers, hubServers, func(servers []string) string { return strings.Join(servers, ",") })
	p.awaitEveryCopy(t)
	p.reconnects = true
	admin, err := testnats.ConnectSeed(t, p.hub, p.adminSeed, keepsTrying)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	p.admin = admin
	p.stream, err = admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	b := startMoveBench(t, p, smallGroup)
	b.partIsAServer = true
	direct := b.p.newAgent(t, "ses_direct")
	direct.role = contracts.AgentTopicPrefix + direct.identity
	b.traffic.sends(t, b.p, direct.role)
	b.traffic.sends(t, b.second, direct.role)
	b.helper.agents = append(b.helper.agents, direct)
	outage := func(stream string) func() {
		leader := testnats.AwaitStreamLeader(t, p.stream, stream, "").Cluster.Leader
		server := p.cluster.Servers[p.cluster.Member(leader)]
		t.Logf("%s leads %s and stops", leader, stream)
		server.Stop(t)
		return func() {
			testnats.AwaitStreamLeader(t, p.stream, stream, leader)
			server.Start(t)
			p.awaitEveryCopy(t)
			p.awaitReady(t, "the role service", p.serviceURL)
			p.awaitReady(t, "the listener", p.listener.URL)
			p.awaitReady(t, "the second listener", b.second.listener.URL)
		}
	}
	mailbox := func(n topology.RoleMailStream) string { return n.Name() }
	for _, stream := range []string{mailbox(2), bus.Stream, bus.Stream, mailbox(0)} {
		b.goesOn(t)
		b.stopsAPart(t, func() func() { return outage(stream) })
		b.awaitBack(t)
	}
	b.goesOn(t)
	t.Logf("%d calls met an outage and were sent again", b.traffic.unanswered.Load())
	b.requireNothingLost(t)
}

