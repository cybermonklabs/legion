The repair of the `gap` is pushed: `feat/infra-9590-follow-gap`, head `@@HEAD@@`.

- **The fault:** Envoy's read service can put off a new topic while it does not know which projects are private. Until it answered, `envoy-follow` sent no other change of its list. So a topic of the old copy stayed on the list, and the copy handed on nothing.
- **Now:** only the topic that is put off waits. The command takes the old copy's topics off at once and goes on with its other topics. After two minutes it names the waiting topic in a line. The read service can never put off taking a topic off: `nativeclient/follows.go`, at the call for an end.
- **Proof so far, in the pod:** a live test with the real read service, which puts a topic off while a newer copy adds a topic and stops. It passes. With the old rule it fails, because the newer copy's topic stays on the list.

**The read service's release:** it says whether a newer copy runs since #22155 (`4cd3655cc9a`), and that commit is in `legion-envoy-v104.0.0`, not in 103.0.1. So one sentence is enough, as you said. The guide and the changelog entry now name 104.0.0. Please name it in INFRA-9529 too. With an older read service a program gets no message, also after a mere restart.

Running next on the cluster at this head: the tests, all 87 planted faults, the tester's six cases, and the speed with its control. I send the result, then open the pull request once #22449 is on `main`.
