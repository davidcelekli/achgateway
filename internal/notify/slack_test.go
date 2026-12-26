// Copyright 2020 The Moov Authors
// Use of this source code is governed by an Apache License
// license that can be found in the LICENSE file.

package notify

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moov-io/ach"
	"github.com/moov-io/achgateway/internal/service"
	"github.com/moov-io/base/log"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
)

func TestSlack(t *testing.T) {
	handler := mux.NewRouter()
	handler.Methods("POST").Path("/webhook").HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bs, _ := io.ReadAll(r.Body)
		if bytes.Contains(bs, []byte(`"text"`)) {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	svc := httptest.NewServer(handler)
	defer svc.Close()

	cfg := &service.Slack{
		ID:         "testing",
		WebhookURL: svc.URL + "/webhook",
	}
	slack, err := NewSlack(cfg)
	require.NoError(t, err)

	msg := &Message{
		Direction: Download,
		Filename:  "20200529-152259.ach",
		File:      ach.NewFile(),
	}
	ctx := context.Background()

	if err := slack.Info(ctx, msg); err != nil {
		t.Fatal(err)
	}

	if err := slack.Critical(ctx, msg); err != nil {
		t.Fatal(err)
	}
}

func TestSlack__Status(t *testing.T) {
	tests := []struct {
		status  int
		wantErr string
	}{
		{status: http.StatusOK},
		{status: http.StatusNoContent},
		{status: http.StatusMultipleChoices, wantErr: "status 300"},
		{status: http.StatusNotFound, wantErr: "status 404"},
		{status: http.StatusTooManyRequests, wantErr: "status 429"},
		{status: http.StatusInternalServerError, wantErr: "status 500"},
	}
	retries := map[string]*service.NotificationRetries{
		"without retry": nil,
		"with retry":    {Interval: time.Millisecond, MaxRetries: 3},
	}

	for _, test := range tests {
		for name, retryConfig := range retries {
			t.Run(fmt.Sprintf("%d %s", test.status, name), func(t *testing.T) {
				var requests atomic.Int32
				svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					w.WriteHeader(test.status)
				}))
				t.Cleanup(svc.Close)

				slack, err := NewSlack(&service.Slack{ID: "testing", WebhookURL: svc.URL + "/webhook"})
				require.NoError(t, err)

				buf, logger := log.NewBufferLogger()
				sender := &MultiSender{
					logger:      logger,
					senders:     []Sender{slack},
					retryConfig: retryConfig,
				}
				msg := &Message{
					Direction: Upload,
					Filename:  "20200529-152259.ach",
					File:      ach.NewFile(),
				}

				infoErr := sender.Info(context.Background(), msg)
				criticalErr := sender.Critical(context.Background(), msg)
				require.Equal(t, int32(2), requests.Load()) // a refused message is not sent again

				if test.wantErr == "" {
					require.NoError(t, infoErr)
					require.NoError(t, criticalErr)
					require.Contains(t, buf.String(), "sent 1 info notifications to Slack")
					require.Contains(t, buf.String(), "sent 1 critical notifications to Slack")
					return
				}

				for _, err := range []error{infoErr, criticalErr} {
					require.ErrorContains(t, err, test.wantErr)
					require.NotContains(t, err.Error(), svc.Listener.Addr().String())
					require.NotContains(t, err.Error(), "/webhook")
				}
				require.NotContains(t, buf.String(), "sent 1")
			})
		}
	}
}

func TestSlack__marshal(t *testing.T) {
	tests := []struct {
		desc          string
		status        uploadStatus
		msg           *Message
		shouldContain []string
	}{
		{
			desc:   "successful upload with hostname",
			status: success,
			msg: &Message{
				Direction: Upload,
				Filename:  "myfile.txt",
				Hostname:  "ftp.mybank.com:1234",
				File:      ach.NewFile(),
			},
			shouldContain: []string{
				"SUCCESSFUL upload of myfile.txt to ftp.mybank.com:1234",
				"0 Entries | Debits: 0.00 | Credits: 0.00",
			},
		},
		{
			desc:   "failed upload with hostname",
			status: failed,
			msg: &Message{
				Direction: Upload,
				Filename:  "myfile.txt",
				Hostname:  "ftp.mybank.com:1234",
				File:      ach.NewFile(),
			},
			shouldContain: []string{
				"FAILED upload of myfile.txt to ftp.mybank.com:1234",
			},
		},
		{
			desc:   "successful download",
			status: success,
			msg: &Message{
				Direction: Download,
				Filename:  "myfile.txt",
				Hostname:  "ftp.mybank.com:1234",
				File:      ach.NewFile(),
			},
			shouldContain: []string{
				"SUCCESSFUL download of myfile.txt from ftp.mybank.com:1234 with ODFI server",
			},
		},
		{
			desc:   "failed download",
			status: failed,
			msg: &Message{
				Direction: Download,
				Filename:  "myfile.txt",
				Hostname:  "ftp.mybank.com:1234",
				File:      ach.NewFile(),
			},
			shouldContain: []string{
				"FAILED download of myfile.txt from ftp.mybank.com:1234 with ODFI server",
			},
		},
	}

	for _, test := range tests {
		actual := marshalSlackMessage(test.status, test.msg)
		for i := range test.shouldContain {
			require.Contains(t, actual, test.shouldContain[i])
		}
	}
}
