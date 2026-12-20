package sema_test

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/asmsh/sema"
)

func helperTestGroupRace() {
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Millisecond)
	defer cancel()

	sg := sema.NewGroup(1)

	sg.Reserve()

	go func() {
		if sg.ReserveN(ctx.Done(), 1) {
			sg.Free()
		}
	}()
	go func() {
		if sg.ReserveN(ctx.Done(), 1) {
			sg.Free()
		}
	}()

	context.AfterFunc(ctx, func() { sg.Free() })

	sg.Wait()
}

func TestGroupRace(t *testing.T) {
	t.Parallel()
	n := 100
	for range n {
		helperTestGroupRace()
	}
}

func helperTestGroupRacePanic(t *testing.T) bool {
	numGoroutines := 5
	recoverChan := make(chan any, numGoroutines)
	handleRecover := func() {
		v := recover()
		if v != nil && v != "sema.Group: negative group counter" {
			t.Errorf("Free misue went unnoticed: %v", v)
		}
		recoverChan <- v
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	sg := sema.NewGroup(1)

	sg.Reserve()

	go func() {
		defer handleRecover()
		if sg.ReserveN(ctx.Done(), 1) {
			sg.Free()
		}
	}()

	// only one of the below Free calls below should succeed,
	// the rest should panic.
	for range numGoroutines - 1 {
		context.AfterFunc(ctx, func() {
			defer handleRecover()
			sg.Free()
		})
	}

	sg.Wait()

	// retrieve the panic results.
	var panics []any
	for range numGoroutines {
		v := <-recoverChan
		if v == nil {
			continue
		}
		panics = append(panics, v)
	}

	// check the results for the expected number of panics.
	// note: we are expecting 2 successes.
	success := false
	if len(panics) == numGoroutines-2 {
		success = true
	}

	return success
}

func TestGroupRacePanic(t *testing.T) {
	t.Parallel()
	success := true
	for range 100 {
		ret := helperTestGroupRacePanic(t)
		success = success && ret
	}
	if !success {
		t.Errorf("Free failed when racing")
	}
}

// merely returning from it without panics is a success.
func helperTestGroupRaceWait(t *testing.T) {
	numGoroutines := 10

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	sg := sema.NewGroup(numGoroutines)

	sg.ReserveN(nil, numGoroutines)

	// arrange to free the reserved N, 1 by 1, once ctx is closed.
	for range numGoroutines {
		context.AfterFunc(ctx, func() { sg.Free() })
	}

	// arrange for multiple goroutines to wait for sg,
	// competing with the arranged free calls above.
	// it could be really any number of goroutines, but sticking to n.
	wg := sync.WaitGroup{}
	wg.Add(numGoroutines)
	for range numGoroutines {
		context.AfterFunc(ctx, func() {
			defer wg.Done()

			sg.Wait()
		})
	}

	// wait for all ongoing sg.Wait calls, without pre-initiating the WaitChan.
	wg.Wait()
}

// merely returning from it without any panics is a success.
func TestGroupRaceWait(t *testing.T) {
	t.Parallel()
	for range 100 {
		helperTestGroupRaceWait(t)
	}
}

func helperGroupReserveFree(wg *sync.WaitGroup, sg *sema.Group) {
	defer wg.Done()
	sg.Reserve()
	go func() {
		time.Sleep(10 * time.Millisecond)
		sg.Free()
	}()
}

func helperGroupTryReserveFree(wg *sync.WaitGroup, sg *sema.Group) bool {
	defer wg.Done()
	if sg.TryReserveN(1) {
		go func() {
			time.Sleep(10 * time.Millisecond)
			sg.Free()
		}()
		return true
	}
	return false
}

func TestGroupFlow(t *testing.T) {
	t.Parallel()

	n := 10
	wg := sync.WaitGroup{}
	sg := sema.NewGroup(n)

	wg.Add(n)
	for range n {
		go helperGroupReserveFree(&wg, sg)
	}
	wg.Wait()

	wg.Add(1)
	go func() {
		if helperGroupTryReserveFree(&wg, sg) {
			t.Errorf("TryReserve() should be false")
		}
	}()
	wg.Wait()

	sg.Wait()

	wg.Add(1)
	go func() {
		if !helperGroupTryReserveFree(&wg, sg) {
			t.Errorf("TryReserve() should be true")
		}
	}()
	wg.Wait()

	sg.Wait()
}

func TestGroupCounters(t *testing.T) {
	t.Parallel()
	n := 10

	t.Run("the size has to be equal to init size", func(t *testing.T) {
		sg := sema.NewGroup(n)

		if sg.Size() != n {
			t.Errorf("Group size should be %d, got %d", n, sg.Size())
		}
	})

	t.Run("the counters must be zero before any usage", func(t *testing.T) {
		sg := sema.NewGroup(n)

		if active := sg.ActiveCount(); active != 0 {
			t.Errorf("Group active count should be 0, got %d", active)
		}
		if pending := sg.PendingCount(); pending != 0 {
			t.Errorf("Group pending count should be 0, got %d", pending)
		}
	})

	t.Run("the counters must be accurate after non-blocking reserve", func(t *testing.T) {
		sg := sema.NewGroup(n)

		sg.Reserve()
		if active := sg.ActiveCount(); active != 1 {
			t.Errorf("Group active count should be 1, got %d", active)
		}
		if pending := sg.PendingCount(); pending != 0 {
			t.Errorf("Group pending count should be 0, got %d", pending)
		}

		sg.Free()
		if active := sg.ActiveCount(); active != 0 {
			t.Errorf("Group active count should be 0, got %d", active)
		}
		if pending := sg.PendingCount(); pending != 0 {
			t.Errorf("Group pending count should be 0, got %d", pending)
		}
	})

	t.Run("the counters must be accurate after blocking reserve", func(t *testing.T) {
		sg := sema.NewGroup(n)

		// take 1 to make the below ReserveN blocks.
		sg.Reserve()

		reserveNDone := make(chan struct{})
		freeReady := make(chan struct{})
		freeDone := make(chan struct{})
		go func() {
			sg.ReserveN(nil, n) // this blocks.

			close(reserveNDone)
			<-freeReady

			sg.FreeN(n)

			close(freeDone)
		}()

		// wait until the above ReserveN blocks.
		for sg.TryReserveN(1) {
			sg.Free()
		}

		if active := sg.ActiveCount(); active != 1 {
			t.Errorf("Group active count should be %d, got %d", 1, active)
		}
		if pending := sg.PendingCount(); pending != n {
			t.Errorf("Group pending count should be %d, got %d", n, pending)
		}

		// wake up the blocked ReserveN call.
		sg.Free()

		// wait until the Free wakes up the blocked ReserveN.
		<-reserveNDone

		if active := sg.ActiveCount(); active != n {
			t.Errorf("Group active count should be %d, got %d", n, active)
		}
		if pending := sg.PendingCount(); pending != 0 {
			t.Errorf("Group pending count should be %d, got %d", 0, pending)
		}

		// unblock the Free call and wait for it to finish.
		close(freeReady)
		<-freeDone

		if active := sg.ActiveCount(); active != 0 {
			t.Errorf("Group active count should be %d, got %d", 0, active)
		}
		if pending := sg.PendingCount(); pending != 0 {
			t.Errorf("Group pending count should be %d, got %d", 0, pending)
		}
	})

	t.Run("the counters must be as expected after canceled reserve", func(t *testing.T) {
		sg := sema.NewGroup(n)

		sg.Reserve()

		// this blocks until the ReserveN below is executed,
		// then closes the doneChan and returns.
		doneChan := make(chan struct{})
		go func() {
			// wait until the ReserveN blocks.
			for sg.TryReserveN(1) {
				sg.Free()
			}

			// since the ReserveN is executed, and there's no room
			// for it, it must block.
			if active := sg.ActiveCount(); active != 1 {
				t.Errorf("Group active count should be 1, got %d", active)
			}
			// at least n,
			if pending := sg.PendingCount(); pending < n || pending > 2*n {
				t.Errorf("Group pending count should be %d, got %d", n, pending)
			}

			close(doneChan)

			sg.Free()
		}()

		// this blocks until the ReserveN below is executed,
		// which triggers the above TryReserveN to return,
		// which causes the doneChan to be closed.
		go func() {
			// wait for the TryReserveN to return.
			<-doneChan

			// make sure the counter can only go down.
			if active := sg.ActiveCount(); active > 1 {
				t.Errorf("Group active count should not be more than 1, got %d", active)
			}
		}()

		wg := sync.WaitGroup{}
		wg.Add(1)
		go func() {
			defer wg.Done()

			if got := sg.ReserveN(doneChan, n); got != false {
				t.Errorf("ReserveN with closed done chan returned wrong result: want false, got %v", got)
			}
		}()

		if got := sg.ReserveN(doneChan, n); got != false {
			t.Errorf("ReserveN with closed done chan returned wrong result: want false, got %v", got)
		}

		// wait for the ReserveN to execute, block, abort, and return.
		wg.Wait()

		if active := sg.ActiveCount(); active != 0 {
			t.Errorf("Group active count should be 0, got %d", active)
		}
		if pending := sg.PendingCount(); pending != 0 {
			t.Errorf("Group pending count should be 0, got %d", pending)
		}
	})

	t.Run("the counters must be as expected after wait calls", func(t *testing.T) {
		sg := sema.NewGroup(n)

		sg.Reserve()

		ctx, cancel := context.WithCancel(context.Background())
		context.AfterFunc(ctx, func() {
			sg.Free()
		})

		go func() {
			for sg.TryReserveN(1) {
				sg.FreeN(1)
			}

			cancel()
		}()

		if got := sg.ReserveN(ctx.Done(), n); got != false {
			t.Errorf("ReserveN with canceled context chan returned wrong result: want false, got %v", got)
		}

		sg.Wait()

		if active := sg.ActiveCount(); active != 0 {
			t.Errorf("Group active count should be 0, got %d", active)
		}
		if pending := sg.PendingCount(); pending != 0 {
			t.Errorf("Group pending count should be 0, got %d", pending)
		}
	})
}

// Every Wait call must return once the Group reaches zero, including the ones
// that start while the last Free call is running.
//
// Two Wait calls can both find the Group non-zero with no channel set, and
// race to set one. In between, the last Free call can run, and find no channel
// to close:
//
//	Wait 1                Wait 2                Free (last)
//	------                ------                -----------
//	no channel,           no channel,
//	Group is non-zero     Group is non-zero
//	                                            counter: 1 -> 0
//	                                            no channel, nothing to close
//	sets its channel,
//	Group is zero now,
//	returns
//	                      fails to set its own,
//	                      takes Wait 1's channel,
//	                      which nothing will close
func TestGroupWaitRaceLastFree(t *testing.T) {
	sizes := []int{0, 2}
	for _, size := range sizes {
		t.Run(fmt.Sprintf("size=%d", size), func(t *testing.T) {
			t.Parallel()

			const waiters = 4
			iters := 300_000
			if testing.Short() {
				iters = 30_000
			}

			for i := range iters {
				sg := sema.NewGroup(size)
				sg.Reserve()

				done := make(chan struct{}, waiters)
				for range waiters {
					go func() {
						sg.Wait()
						done <- struct{}{}
					}()
				}
				go sg.Free()

				for range waiters {
					select {
					case <-done:
					case <-time.After(10 * time.Second):
						t.Fatalf("iteration %d: a Wait call is still blocked with ActiveCount=%d",
							i, sg.ActiveCount(),
						)
					}
				}
			}
		})
	}
}

// A Free call must not wake up a Wait call, or close a WaitChan channel, on
// behalf of a zero that the Group has already left.
//
// Free updates the counter first, and notifies the wait calls after, based on
// the counter value it got from that update. In between, the Group can leave
// zero again and a wait call can start:
//
//	Free (goroutine)                      caller
//	----------------                      ------
//	counter: 1 -> 0
//	                                      Reserve: counter 0 -> 1
//	                                      WaitChan: creates the channel,
//	                                        since the Group is non-zero
//	notify with the stale zero:
//	  closes the channel
//
// The channel is then closed while there's still a reservation that hasn't
// been freed, so a Wait call returns before the work it's waiting for is done.
func TestGroupWaitChanStaleFree(t *testing.T) {
	sizes := []int{0, 2}
	for _, size := range sizes {
		t.Run(fmt.Sprintf("size=%d", size), func(t *testing.T) {
			t.Parallel()

			iters := 2_000_000
			if testing.Short() {
				iters = 200_000
			}

			for i := range iters {
				sg := sema.NewGroup(size)

				// the first reservation is freed concurrently with the rest.
				sg.Reserve()
				freed := make(chan struct{})
				go func() {
					sg.Free()
					close(freed)
				}()

				// the second reservation is held for the whole check.
				sg.Reserve()
				waitChan := sg.WaitChan()

				// once the first Free has fully returned, nothing else can
				// close the channel until the second reservation is freed.
				<-freed
				select {
				case <-waitChan:
					t.Fatalf("iteration %d: WaitChan is closed with ActiveCount=%d",
						i, sg.ActiveCount())
				default:
				}

				// freeing the last reservation must close the channel, and
				// it's closed by the time Free returns.
				sg.Free()
				select {
				case <-waitChan:
				default:
					t.Fatalf("iteration %d: WaitChan isn't closed after the last Free", i)
				}
			}
		})
	}
}

// helperWaitGroupCounts blocks until the Group's counters reach the provided
// values, which is how the tests below know that their Reserve calls are
// blocked, before moving on.
func helperWaitGroupCounts(t *testing.T, sg *sema.Group, pending, active int) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for sg.PendingCount() != pending || sg.ActiveCount() != active {
		if time.Now().After(deadline) {
			t.Fatalf("Group counters are stuck at pending=%d active=%d, want pending=%d active=%d",
				sg.PendingCount(), sg.ActiveCount(), pending, active)
		}
		runtime.Gosched()
	}
}

// A FreeN call that frees room for more than one blocked Reserve call must
// let all of them in, without waiting for any further Free call.
//
// A Free call notifies a single blocked call, so the one that gets in has to
// pass the notification on, for as long as there's room.
func TestGroupFreeNWakesAll(t *testing.T) {
	t.Parallel()

	const size = 2
	iters := 20_000
	if testing.Short() {
		iters = 2_000
	}

	for i := range iters {
		sg := sema.NewGroup(size)
		sg.ReserveN(nil, size)

		// block as many Reserve calls as there's going to be room for.
		got := make(chan struct{}, size)
		for range size {
			go func() {
				sg.Reserve()
				got <- struct{}{}
			}()
		}
		helperWaitGroupCounts(t, sg, size, size)

		sg.FreeN(size)

		for n := range size {
			select {
			case <-got:
			case <-time.After(10 * time.Second):
				t.Fatalf("iteration %d: only %d of %d Reserve calls got in after FreeN(%d): pending=%d active=%d",
					i, n, size, size, sg.PendingCount(), sg.ActiveCount())
			}
		}

		sg.FreeN(size)
	}
}

// A blocked call that needs more room than there is holds back the smaller
// calls that come after it, even the ones there's room for.
// Once that call aborts, all the smaller calls that fit must get in, without
// waiting for any Free call.
func TestGroupAbortWakesAll(t *testing.T) {
	t.Parallel()

	const size = 3
	iters := 20_000
	if testing.Short() {
		iters = 2_000
	}

	for i := range iters {
		sg := sema.NewGroup(size)

		// leave room for 2.
		sg.Reserve()

		// the big call needs the whole Group, so it blocks.
		abort := make(chan struct{})
		bigDone := make(chan bool, 1)
		go func() { bigDone <- sg.ReserveN(abort, size) }()
		helperWaitGroupCounts(t, sg, size, 1)

		// the small calls fit, but block behind the big one.
		const smalls = size - 1
		got := make(chan struct{}, smalls)
		for range smalls {
			go func() {
				sg.Reserve()
				got <- struct{}{}
			}()
		}
		helperWaitGroupCounts(t, sg, size+smalls, 1)

		close(abort)
		if <-bigDone {
			t.Fatalf("iteration %d: the aborted call got in", i)
		}

		for n := range smalls {
			select {
			case <-got:
			case <-time.After(10 * time.Second):
				t.Fatalf("iteration %d: only %d of %d Reserve calls got in after the abort: pending=%d active=%d",
					i, n, smalls, sg.PendingCount(), sg.ActiveCount())
			}
		}

		sg.FreeN(size)
	}
}
