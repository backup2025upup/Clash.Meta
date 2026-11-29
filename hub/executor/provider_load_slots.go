//go:build !ios

package executor

func providerLoadSlots() chan struct{} {
	return make(chan struct{}, concurrentCount)
}
