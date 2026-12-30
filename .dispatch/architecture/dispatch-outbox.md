---
title: Event outbox that publishes events to NATS
parent: dispatch-platform
depends_on:
  clock: build
  contracts: build
  dispatch-asks: build
  dispatch-docs: runtime
  dispatch-duty: build
  dispatch-events: build
  dispatch-graph: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-posts: build
  dispatch-projects: build
  dispatch-store: build
  dispatch-text: build
  envoy: build
  envoy-eventline: build
  envoy-listener: build
paths: [packages/envoy/internal/dispatch/outbox, packages/envoy/internal/dispatch/rolesend]
---

Each send on an owner subject and each dependency wake is placed by a reading of its project's visibility and newest switch, made after the batch was read and used for at most five seconds.
A project whose visibility and newest switch disagree takes the private subject.
An event written while its project was private takes the private subject for good, also once the project is public again.
An event that does not say what its project was at the write goes out in public only where the project never had a switch.
Each reading has its own bus window, which refuses a write past the reading's life; the send is then decided again, and after three expired readings its event waits with no attempt counted.
An issue, project or document event carries that reading as `sent_visibility` and `sent_revision`.

A private event of these families has no public copy, and keeps the message identity of its public project-keyed subject.
Legion plan and step record payloads go to one record subject, public or private by the same rule for the issue's project, and have the message identity of the public one in both cases.
Missing visibility leaves the event owed for retry and produces no public copy.
A reading that fails, or takes longer than one second, is asked once for its batch: the sends that need it wait with no attempt counted, and copies to agents and roles go on.

A dependency wake within one project takes the lane of the event behind it.
A wake of an issue in another project takes the lane of that project at the send, whatever the project of the event behind it.
It names of that event only its number and time.

A private subject that the NATS server refuses, or that the stream does not capture, leaves its event owed with an attempt counted.
Its owner's later events wait behind it, and other owners' events go on.
