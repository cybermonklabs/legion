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
Each reading has its own bus window, which refuses a write past the reading's life; the send is then decided again, and after three expired readings its event waits with no attempt counted.
An issue, project or document event carries that reading as `sent_visibility` and `sent_revision`.

A private event of these families has no public copy, and keeps the message identity of its public project-keyed subject.
Legion plan and step record payloads go to one record subject selected by the issue project's visibility.
Missing visibility leaves the event owed for retry and produces no public copy.
A reading that fails, or takes longer than one second, is asked once for its batch: the sends that need it wait with no attempt counted, and copies to agents and roles go on.

A dependency wake uses the target project's private lane when that project is private.
A source in another project that must take the private lane, by its visibility or by a newest switch that disagrees with it, wakes no target.

A private subject that the NATS server refuses, or that the stream does not capture, leaves its event owed with an attempt counted.
Its owner's later events wait behind it, and other owners' events go on.
