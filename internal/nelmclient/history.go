package nelmclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/werf/nelm/v2/pkg/common"
	"github.com/werf/nelm/v2/pkg/release"
)

// DeployTypeUpgrade is PlanResult.DeployType when nelm plans an upgrade of a
// release that already has a deployed revision (as opposed to "Initial", no
// history at all, or "Install", only failed/uninstalled history).
const DeployTypeUpgrade = string(common.DeployTypeUpgrade)

// DeployTypeInitial is PlanResult.DeployType when the release has no stored
// record at all in the configured backend: nelm plans its first install.
// Every other deploy type means a release of that name exists there.
const DeployTypeInitial = string(common.DeployTypeInitial)

// ReleaseHistory summarizes a release's stored revision history: what the
// provider's pre-install guards need and ReleaseGet does not expose (whether
// nelm would upgrade rather than install, and when the last record was
// written, which nelm v1's ReleaseGet always reported as zero).
type ReleaseHistory struct {
	// Revision and Status describe the LAST stored record, the one Helm's
	// pending-* lock lives on. Revision is 0 when the release has no records.
	Revision int
	Status   string

	// LastDeployed is when the last record was written. Helm and nelm both
	// stamp it on every create/update of a record, so for a pending-* record
	// it is when the in-flight operation started. Zero if the record carries
	// no timestamp.
	LastDeployed time.Time

	// Deployed reports whether a deployed (or superseded) revision exists
	// since the last uninstall: exactly nelm's condition for upgrading the
	// release (DeployTypeUpgrade) rather than installing it, i.e. the
	// release's objects are live and owned by it. A history of failed first
	// install attempts, or one ending in an uninstall, is not Deployed.
	Deployed bool
}

// Exists reports whether the release has any stored record at all.
func (h *ReleaseHistory) Exists() bool {
	return h != nil && h.Revision > 0
}

// IsPending reports whether the last record is pending-install,
// pending-upgrade or pending-rollback: an operation is in flight, or one was
// interrupted before it could record its outcome. Helm treats this as the
// release's lock; nelm itself does not (it classes pending-* as failed and
// installs over it).
func (h *ReleaseHistory) IsPending() bool {
	return h != nil && strings.HasPrefix(h.Status, "pending-")
}

// History reads the release's stored revisions straight from release storage
// (the same BuildHistory nelm's own install runs) and summarizes them. A
// release with no records is not an error: it yields a zero ReleaseHistory
// (Exists false).
//
// nelm v2 lists a release's revisions from the storage objects' metadata
// alone (their name, owner, status and version labels) and decodes no
// release body for that, so History then reads only the last record's body,
// for its last_deployed time (LastDeployed). It needs to list and get the
// release storage objects (Secrets or ConfigMaps) in the namespace; nelm v1
// listed them with their bodies, which needed list only.
//
// A release uninstalled between the listing and that read has no history,
// once a second listing finds no record.
//
// It reuses the cached kube.ClientFactory (ensureKubeFactory) rather than
// building a fresh one per call like the action package does.
func (c *Client) History(ctx context.Context, name, namespace, storageDriver string, timeout time.Duration) (*ReleaseHistory, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	factory, err := c.ensureKubeFactory(ctx)
	if err != nil {
		return nil, err
	}

	storage, err := release.NewReleaseStorage(ctx, namespace, storageDriver, factory, release.ReleaseStorageOptions{})
	if err != nil {
		return nil, fmt.Errorf("construct release storage: %w", err)
	}

	// The last record can disappear between the listing and the read of its
	// body: an uninstall deletes every record. List again once, as nelm's
	// own read of a release's latest revision (GetRelease) does: an empty
	// listing then is an absent release; a last record that is gone again is
	// an error, as in GetRelease, since the release may still have others.
	for attempt := 0; ; attempt++ {
		history, err := release.BuildHistory(ctx, name, storage)
		if err != nil {
			return nil, fmt.Errorf("build release history: %w", err)
		}

		revisions := history.Revisions()

		out := summarizeHistory(revisions)

		last, ok := lo.Last(revisions)
		if !ok {
			return out, nil
		}

		summary, err := storage.LoadRevisionSummary(ctx, last)
		if errors.Is(err, release.ErrReleaseNotFound) && attempt == 0 {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("read revision %d of release %q: %w", last.Version, name, err)
		}

		out.LastDeployed = summary.DeployedAt

		return out, nil
	}
}

// summarizeHistory is History's pure half, on revisions sorted by ascending
// version (BuildHistory's order): everything but LastDeployed, which only the
// last revision's body holds.
func summarizeHistory(revisions []release.Revision) *ReleaseHistory {
	out := &ReleaseHistory{
		Deployed: len(release.DeployedRevisions(revisions)) > 0,
	}

	last, ok := lo.Last(revisions)
	if !ok {
		return out
	}

	out.Revision = last.Version
	out.Status = last.Status

	return out
}
