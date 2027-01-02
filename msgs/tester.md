The `gap` has a new head, so here is the new pair of commits for your copy of the cases:

- **The pull request's branch:** `@@HEAD@@` on `feat/infra-9590-follow-gap`.
- **The same merged with #22411, for your cases:** `@@CASES@@` on `scratch/infra-9590-gap-cases`.

What changed since `3d42b329e09d`: a topic that Envoy puts off no longer stops the messages of the others. Before, the command sent no other change of its list until Envoy had answered. My live test for it is `TestFollow_ATopicThatEnvoyPutsOffStopsNothing` in `cmd/envoy-follow`. It removes the read service's knowledge of the private projects, so that the real service puts the topic off. A newer copy then adds a repository of its own and stops, and the older one has to take it off the list and go on.

I run your six cases, the speed and its control at this pair too, and send you the runs.
