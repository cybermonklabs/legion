# A pod that stops answering

An issue pod can freeze: its processes no longer run, and Kubernetes still reads the pod as running.
The daemon replaces such a pod without a person.
The agents keep their tasks and their conversations, and go on in the new pod.

## How the daemon knows

The container `roles` has a readiness probe, which asks the launcher in that container every 10 seconds over HTTP, also in a pod in a microVM.
The launcher answers 200 while it can take an order of the daemon for each of its roles.
It does so also during a long tool call, while an agent ends slowly and while the daemon or Dispatch is down.
When it cannot take the lock that each order needs within 5 seconds, for example after a deadlock, it answers 503.
After 30 failed answers in a row, 5 minutes, Kubernetes marks the container as not ready, and the daemon asks for the end of the pod.
The daemon reads the mark of the container and not only the mark of the pod.
When a node stops reporting to Kubernetes, only the pod is marked, so the pods of a silent node stay.

A container that was not ready since its present start is not frozen.
Only a start of an agent that waits for it ends its pod, when the container has run for longer than `worker_boot_timeout_seconds`.
That start is charged to the agent as before.

The daemon also replaces a pod that only the daemon does not reach.
It looks at each agent every `probe_interval_seconds`, 30 by default, and sees whether the launcher of its pod is connected.
It replaces the pod when it found no connection for 5 minutes, the container was ready all that time, and the launcher of another pod was connected all that time.
When no launcher is connected, the fault is on the daemon's side, and no pod is replaced.
One connection of the pod or a restart of the daemon starts these 5 minutes again.

A connection that breaks without an end counts as lost after about 2.5 minutes, when the keepalive of TCP gets no answer.
When the daemon sent something into the broken connection, the system can first try for about 15 minutes to deliver it.

On a node older than Kubernetes 1.35, a restart of the kubelet marks each container with a readiness probe as not ready until its next answer.
The daemon then replaces the pods of that node, so use nodes of 1.35 or later.

## What happens then

The daemon suspends the pod's Sandbox, which deletes the pod, and puts the mark `legion.dev/frozen-pod` on the Sandbox.
While the mark is on, no agent of the issue starts, because a process of the old pod could still write to the same files.
A start that waits for the mark is not charged to the agent.

The daemon takes the mark off when it sees a proof that the old pod ended:

- the kubelet reports the end of the container, or

- Kubernetes deletes the pod because its node is gone (the condition `DisruptionTarget` with the reason `DeletionByPodGC`).

The claim's `lastDeathCause` then says that the pod was replaced because its launcher no longer answered.

## When the end is not proved

When the end is not proved 10 minutes after the replacement began, the next start of an agent tells the architect of the issue once.
The notice names the node and says what to do.
When the architect ran in that pod, the nearest architect above it that runs gets the notice.
When there is none, the notice is a comment on the issue, and the fleet alert `claim_relaunch_refused` opens for that architect.

- The pod is still there: retire its node.
  When Kubernetes confirms the end of the pod, the new pod starts by itself.

- The pod is gone, for example because a person deleted it by force: make sure that its node is gone, then take the mark off with the command in the notice.
  `kubectl annotate sandboxes.agents.x-k8s.io -n <namespace> <sandbox> legion.dev/frozen-pod-`

The daemon sees a proof only while it runs.
When the old pod ends while the daemon is away, or a person deletes the Node by hand, the mark stays, and the notice asks for the second step.

## When a pod freezes again within 6 hours

The daemon ends the second pod in the same way, and stops the issue's agents that ran in it.
The architect gets one notice that a person must look.
A message, a new task, an event of the issue or a command of the controller does not start those agents.
Only a person starts each of them, with `legion claims retry --claim <claim>`.
