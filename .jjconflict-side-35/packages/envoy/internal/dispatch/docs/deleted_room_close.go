package docs

func (s *Service) closeDeletedRoomSockets(room string) {
	instance := s.liveInstance(room)
	if instance == nil {
		return
	}
	instance.closeSocketsForDelete(s.safeDeleteHooks.EarlierPageClosedWith4410())
	s.awaitClosedSockets(room, instance)
}

func (instance *roomInstance) closeSocketsForDelete(earlier4410 bool) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.deleted, instance.delivery.deletedEarlier4410 = true, earlier4410
	for admission := range instance.delivery.sockets {
		instance.closeSocketLocked(admission)
	}
}

func (instance *roomInstance) failDeliveryForDelete(cause error, earlier4410 bool) {
	if instance == nil {
		return
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.failDeliveryLocked(cause)
	instance.delivery.deleted, instance.delivery.deletedEarlier4410 = true, earlier4410
}

func deletedRoomClose(admission *schemaAdmission, earlier4410 bool) deleteClose {
	return earlierPageClose(admission.earlierPage, earlier4410, "the document was deleted")
}
