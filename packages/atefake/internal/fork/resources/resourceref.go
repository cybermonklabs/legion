// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package resources

import (
	"go.ate.dev/substrate/api/ateapi/v1"
)

// Resource is any Atespaced resource message carrying the common metadata.
type Resource interface {
	GetMetadata() *ateapi.ResourceMetadata
}

// ResourceRef identifies an Atespaced resource by the (atespace, name).
type ResourceRef[R Resource] struct {
	// Atespace is the isolation boundary the resource was created into. Required.
	Atespace string
	// Name is the resource's name, unique within Atespace. Required.
	Name string
}

func (r ResourceRef[R]) String() string {
	return r.Atespace + "/" + r.Name
}

// resourceRefFromObjectRef converts a wire reference to the in-process form.
func resourceRefFromObjectRef[R Resource](ref *ateapi.ObjectRef) ResourceRef[R] {
	return ResourceRef[R]{Atespace: ref.GetAtespace(), Name: ref.GetName()}
}

// ActorRef identifies an actor by the (atespace, name).
type ActorRef = ResourceRef[*ateapi.Actor]

// ActorRefFromObjectRef converts a wire reference to an ActorRef.
func ActorRefFromObjectRef(ref *ateapi.ObjectRef) ActorRef {
	return resourceRefFromObjectRef[*ateapi.Actor](ref)
}

// ActorRefFromActor returns the reference addressing the given actor.
func ActorRefFromActor(a *ateapi.Actor) ActorRef {
	return ActorRef{
		Atespace: a.GetMetadata().GetAtespace(),
		Name:     a.GetMetadata().GetName(),
	}
}
