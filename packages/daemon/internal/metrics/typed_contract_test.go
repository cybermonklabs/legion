package metrics

import "time"

var (
	_ func(*Registry, Consumer, time.Duration)                                              = (*Registry).IntakeWait
	_ func(*Registry, Consumer, IntakeOutcome, IntakeScope)                                 = (*Registry).IntakeMessage
	_ func(*Registry, Consumer, int)                                                        = (*Registry).SetIntakePending
	_ func(*Registry, Consumer, time.Duration)                                              = (*Registry).SetIntakeOldest
	_ func(*Registry, FrameClass, StreamDirection, int)                                     = (*Registry).StreamBytes
	_ func(*Registry, StreamKind)                                                           = (*Registry).StreamReconnect
	_ func(*Registry, OutboxKind, OutboxOutcome)                                            = (*Registry).OutboxEffect
	_ func(*Registry, Role, TurnOutcome, time.Duration)                                     = (*Registry).Turn
	_ func(*Registry, Phase, time.Duration)                                                 = (*Registry).StepNextStart
	_ func(*Registry, StartKind, time.Duration)                                             = (*Registry).Launch
	_ func(*Registry, PodStage, time.Duration)                                              = (*Registry).PodStartStage
	_ func(*Registry, AdmissionReason, int)                                                 = (*Registry).AdmissionWaiting
	_ func(*Registry, StrandedReason, Phase, int)                                           = (*Registry).IssueStranded
	_ func(*Registry, RoutePattern, HTTPStatus, time.Duration, int)                         = (*Registry).HTTPRequest
	_ func(*Registry, KubePurpose, KubeTrigger, KubeVerb, KubeResource, int, time.Duration) = (*Registry).KubeRequest
	_ func(*Registry, GitHubApp, Installation, GitHubBucket, float64, float64)              = (*Registry).GitHubRate
)
