package api

// 20261225114327 task-delivery-authorization: the launcher checks a pending task delivery
// with its boot token, process generation, delivery ID, and exact task launch. A plugin's
// session-authenticated request still reads or acknowledges its pending task text.
const taskDeliveryAuthorizationContract = 20261225114327

func init() {
	registerEntry(contractEntry{id: taskDeliveryAuthorizationContract, slug: "task-delivery-authorization"})
}
