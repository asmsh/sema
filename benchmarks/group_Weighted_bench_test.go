// Copyright 2017 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Note: this file is copied from: golang.org/x/sync/semaphore.semaphore_bench_test.go file.
// It's been modified to perform the same benchmarks that are done on the semaphore.Weighted type,
// on the sema.Group type.
// It also added a couple of cases and some modifications to always record the allocations.

package benchmarks_test

import (
	"context"
	"fmt"
	"testing"

	"golang.org/x/sync/semaphore"

	"github.com/asmsh/sema"
)

// weighted is an interface matching a subset of *Weighted.  It allows
// alternate implementations for testing and benchmarking.
type weighted interface {
	Acquire(context.Context, int64) error
	TryAcquire(int64) bool
	Release(int64)
}

// semChan implements Weighted using a channel for
// comparing against the condition variable-based implementation.
type semChan chan struct{}

func newSemChan(n int64) semChan {
	return semChan(make(chan struct{}, n))
}

func (s semChan) Acquire(_ context.Context, n int64) error {
	for i := int64(0); i < n; i++ {
		s <- struct{}{}
	}
	return nil
}

func (s semChan) TryAcquire(n int64) bool {
	if int64(len(s))+n > int64(cap(s)) {
		return false
	}

	for i := int64(0); i < n; i++ {
		s <- struct{}{}
	}
	return true
}

func (s semChan) Release(n int64) {
	for i := int64(0); i < n; i++ {
		<-s
	}
}

// semaGroup is an adapter for the sema.Group to work with
// the weighted interface defined in this file.
type semaGroup struct {
	g *sema.Group
}

func newSemaGroup(n int64) semaGroup {
	return semaGroup{g: sema.NewGroup(int(n))}
}

func (s semaGroup) Acquire(ctx context.Context, n int64) error {
	if s.g.ReserveN(ctx.Done(), int(n)) {
		return nil
	}

	return ctx.Err()
}

func (s semaGroup) TryAcquire(n int64) bool {
	return s.g.TryReserveN(int(n))
}

func (s semaGroup) Release(n int64) {
	s.g.FreeN(int(n))
}

// acquireN calls Acquire(size) on sem N times and then calls Release(size) N times.
func acquireN(b *testing.B, sem weighted, size int64, N int) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for j := 0; j < N; j++ {
			sem.Acquire(context.Background(), size)
		}
		for j := 0; j < N; j++ {
			sem.Release(size)
		}
	}
}

// tryAcquireN calls TryAcquire(size) on sem N times and then calls Release(size) N times.
func tryAcquireN(b *testing.B, sem weighted, size int64, N int) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for j := 0; j < N; j++ {
			if !sem.TryAcquire(size) {
				b.Fatalf("TryAcquire(%v) = false, want true", size)
			}
		}
		for j := 0; j < N; j++ {
			sem.Release(size)
		}
	}
}

func BenchmarkNewSeq(b *testing.B) {
	for _, cap := range []int64{1, 128} {
		b.Run(fmt.Sprintf("Weighted-%d", cap), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = semaphore.NewWeighted(cap)
			}
		})
		b.Run(fmt.Sprintf("semChan-%d", cap), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = newSemChan(cap)
			}
		})
		b.Run(fmt.Sprintf("sema.Group-%d", cap), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = sema.NewGroup(int(cap))
			}
		})
	}
}

func BenchmarkAcquireSeq(b *testing.B) {
	for _, c := range []struct {
		cap, size int64
		N         int
	}{
		{1, 1, 1},
		{2, 1, 1},
		{16, 1, 1},
		{128, 1, 1},
		{2, 2, 1},
		{16, 2, 8},
		{128, 2, 64},
		{2, 1, 2},
		{16, 8, 2},
		{128, 64, 2},
	} {
		for _, w := range []struct {
			name string
			w    weighted
		}{
			{"Weighted", semaphore.NewWeighted(c.cap)},
			{"semChan", newSemChan(c.cap)},
			{"sema.Group", newSemaGroup(c.cap)},
		} {
			b.Run(fmt.Sprintf("%s-acquire-%d-%d-%d", w.name, c.cap, c.size, c.N), func(b *testing.B) {
				acquireN(b, w.w, c.size, c.N)
			})
			b.Run(fmt.Sprintf("%s-tryAcquire-%d-%d-%d", w.name, c.cap, c.size, c.N), func(b *testing.B) {
				tryAcquireN(b, w.w, c.size, c.N)
			})
		}
	}
}

// BenchmarkContended has every goroutine acquire and release in a loop, on a
// semaphore that's smaller than the number of goroutines, so most acquire
// calls block, and most release calls have to wake one up.
//
// The other benchmarks in this file are sequential, so they never block, and
// they don't cover that path.
func BenchmarkContended(b *testing.B) {
	for _, c := range []struct {
		cap, size int64
	}{
		{1, 1},
		{4, 1},
		{4, 2},
		{4, 4},
	} {
		for _, w := range []struct {
			name string
			new  func(n int64) weighted
		}{
			{"Weighted", func(n int64) weighted { return semaphore.NewWeighted(n) }},
			{"semChan", func(n int64) weighted { return newSemChan(n) }},
			{"sema.Group", func(n int64) weighted { return newSemaGroup(n) }},
		} {
			// semChan acquires one at a time, so two calls that each hold a
			// part of what they need can block each other forever.
			if w.name == "semChan" && c.size > 1 {
				continue
			}

			b.Run(fmt.Sprintf("%s-%d-%d", w.name, c.cap, c.size), func(b *testing.B) {
				sem := w.new(c.cap)
				ctx := context.Background()

				b.ReportAllocs()
				b.SetParallelism(4)
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						sem.Acquire(ctx, c.size)
						sem.Release(c.size)
					}
				})
			})
		}
	}
}
