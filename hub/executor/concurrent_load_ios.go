package executor

// Decoding every rule set at once is the start-up peak that the 50 MiB cap of
// an iOS network extension cannot hold.
const concurrentCount = 2

// loadProvider returns before its loads finish, so proxy and rule providers
// share one set of slots instead of each call doubling the peak.
var sharedLoadSlots = make(chan struct{}, concurrentCount)

func providerLoadSlots() chan struct{} {
	return sharedLoadSlots
}
