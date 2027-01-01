# A pod that stops answering

An issue pod can freeze: its processes no longer run, and Kubernetes still reads the pod as running.
The daemon ends such a pod without a person.
The agents keep their tasks and their conversations, and go on in the new pod.
Work in the old pod that no agent pushed can be lost.

## How the daemon knows

The container `roles` has a readiness probe, which asks the launcher in that container every 10 seconds over HTTP, also in a pod in a microVM.
The launcher answers 200 while it can take an order of the daemon for each of its roles.
It does so also during a long tool call, while an agent ends slowly and while the daemon or Dispatch is down.
When it cannot take the lock that each order needs within 5 seconds, for example after a deadlock, it answers 503.
After 30 failed answers in a row, 5 minutes, Kubernetes marks the container as not ready, and the daemon ends the pod.

The daemon reads the mark of the container and not only the mark of the pod.
When a node stops reporting to Kubernetes, only the pod is marked, so the pods of a silent node stay.

A container that was not ready since its present start is not frozen.
Only a start of an agent that waits for it in vain ends its pod, when the container has run for longer than `worker_boot_timeout_seconds` and no launcher of the pod is connected to the daemon.
After a restart, the daemon does not know whether such a start made a process.
It then looks at the pod again and again, and ends it when `worker_boot_timeout_seconds` have passed since the daemon's own start and no launcher of the pod is connected at that look.

A pod that already runs when this release starts has no probe until it is replaced.
On a node older than Kubernetes 1.35, a restart of the kubelet marks each container with a readiness probe as not ready until its next answer.
The daemon then ends the pods of that node, so use nodes of 1.35 or later.

## What happens then

The daemon suspends the pod's Sandbox, which deletes the pod.
For each agent of the pod that had work, the end counts as one death against `launch_failure_limit`, like any other end of its process.
The next start waits until the old pod is gone, as each start does, and makes the new pod.
The claim's `lastDeathCause` says that the launcher did not answer.

Do not delete the old pod by force while its node runs.
Kubernetes then no longer knows the pod, so a new one starts while the processes of the old one can still run.

## When a pod cannot start

When the pod itself fails, no agent of the issue can act.
The daemon then tells the project's controller, once.
It does so after `launch_failure_limit` failures of one of these kinds:

- Starts of one agent in a row that failed because of the pod: the old pod did not go, no new pod came, the pod ended before its launcher ran, or its launcher did not answer in time.

- Pods of the issue that the daemon ended within a day because they did not answer.

The notice names the issue, the pod with its UID, the node, the number of failures and the last error.
The daemon keeps the notice until a controller is there.
It sends no second one for the issue before one of the issue's agents was ready again.

An update whose old pod does not go is not counted itself.
The next start of an agent waits for the same pod, and that failure counts.

A failure of one agent in a pod that runs and answers never counts here.
The architect hears of that one, as before.

The controller may delete the pod and retire the node.
The daemon does not give it that right: its Kubernetes account must allow it.
