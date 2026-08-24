package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"go05-charity-project/internal/auth"
	"go05-charity-project/internal/model"
	"go05-charity-project/internal/store"
)

type synchronizedRefundReadStore struct {
	store.Store
	target  string
	mu      sync.Mutex
	reads   int
	allRead chan struct{}
}

func (s *synchronizedRefundReadStore) GetDonation(ctx context.Context, id string) (model.Donation, error) {
	d, err := s.Store.GetDonation(ctx, id)
	if id != s.target {
		return d, err
	}
	s.mu.Lock()
	s.reads++
	if s.reads == 2 {
		close(s.allRead)
	}
	s.mu.Unlock()
	select {
	case <-s.allRead:
	case <-ctx.Done():
		return model.Donation{}, ctx.Err()
	}
	return d, err
}

func TestConcurrentRefundOnlyAppliesOnce(t *testing.T) {
	now := time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC)
	base := store.NewMemoryStore(nil, nil)
	st := &synchronizedRefundReadStore{Store: base, allRead: make(chan struct{})}
	hasher := auth.NewPasswordHasher()
	svc := NewServices(st, hasher, auth.NewSessionManager(time.Hour), fakeClock{t: now}, DefaultLimits())
	ctx := context.Background()

	orgUser := mustUser(t, st, hasher, "orgrefundrace", "org123x", model.RoleOrg)
	_ = mustOrg(t, svc, st, orgUser)
	donor := mustUser(t, st, hasher, "refundrace", "pass123", model.RoleDonor)
	reserveDonor := mustUser(t, st, hasher, "reservedonor", "pass123", model.RoleDonor)
	p := publishedProject(t, svc, st, orgUser, now)

	d, err := svc.Donation.Donate(ctx, donor, p.ID, model.DonateRequest{AmountCents: 20_000, Channel: model.ChannelWechat})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Donation.Donate(ctx, reserveDonor, p.ID, model.DonateRequest{AmountCents: 30_000, Channel: model.ChannelAlipay}); err != nil {
		t.Fatal(err)
	}
	st.target = d.ID

	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, refundErr := svc.Donation.Refund(ctx, donor, d.ID)
			errs <- refundErr
		}()
	}

	successes := 0
	for i := 0; i < 2; i++ {
		refundErr := <-errs
		if refundErr == nil {
			successes++
			continue
		}
		if !errors.Is(refundErr, model.ErrDonationNotConfirmed) {
			t.Fatalf("unexpected refund error: %v", refundErr)
		}
	}

	project, err := st.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := st.ListLedgerByProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	refundEntries := 0
	for _, entry := range entries {
		if entry.Type == model.LedgerRefund && entry.RefID == d.ID {
			refundEntries++
		}
	}
	gotDonor, err := st.GetUserByID(ctx, donor.ID)
	if err != nil {
		t.Fatal(err)
	}
	if successes != 1 || refundEntries != 1 || project.RaisedCents != 30_000 || gotDonor.TotalDonatedCents != 0 {
		t.Fatalf("successful refunds=%d, refund ledger entries=%d, raised=%d, donor total=%d", successes, refundEntries, project.RaisedCents, gotDonor.TotalDonatedCents)
	}
}
