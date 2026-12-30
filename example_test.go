package emailvalidation_test

// These examples are compiled by `go test` (they have no Output comment, so they do not run: they would need a real
// key). The README and the docs page use the same code.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"email-validation.org/go/emailvalidation"
)

func Example() {
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	result, err := client.Validate(ctx, "accepted@sandbox.email-validation.org", nil) // free test address
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Status, result.Reason, result.Action)
}

func ExampleClient_Validate() {
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"), emailvalidation.WithTimeout(20*time.Second))
	if err != nil {
		log.Fatal(err)
	}
	result, err := client.Validate(context.Background(), "accepted@sandbox.email-validation.org", &emailvalidation.ValidateOptions{
		IPAddress:      "203.0.113.7",
		TimeoutSeconds: 10,
		Fresh:          emailvalidation.Bool(true),
	})
	if err != nil {
		log.Fatal(err)
	}
	switch result.Action {
	case emailvalidation.ActionSend, emailvalidation.ActionSendWithCaution:
		fmt.Println("keep", result.Email)
	case emailvalidation.ActionRemove:
		fmt.Println("remove", result.Email)
	case emailvalidation.ActionRetryLater:
		fmt.Println("check again later", result.Email)
	}
	if result.DidYouMean != nil {
		fmt.Println("did you mean", *result.DidYouMean)
	}
}

func Example_errors() {
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	_, err = client.Validate(context.Background(), "accepted@sandbox.email-validation.org", nil)
	var apiErr *emailvalidation.Error
	switch {
	case err == nil:
		fmt.Println("ok")
	case errors.Is(err, emailvalidation.ErrInsufficientCredits):
		fmt.Println("buy credits")
	case errors.Is(err, emailvalidation.ErrRateLimited):
		if errors.As(err, &apiErr) && apiErr.RetryAfter != nil {
			fmt.Println("retry in", *apiErr.RetryAfter, "s")
		}
	case errors.As(err, &apiErr):
		fmt.Println(apiErr.Kind, apiErr.Status, apiErr.Code, apiErr.RequestID)
	default:
		log.Fatal(err)
	}
}

func ExampleClient_Credits() {
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	credits, err := client.Credits(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("balance", credits.Balance)
	for _, lot := range credits.Lots {
		fmt.Println(lot.Remaining, "expire at", lot.ExpiresAt)
	}

	usage, err := client.Usage(ctx, &emailvalidation.UsageParams{From: "2026-12-01", To: "2026-12-20", GroupBy: emailvalidation.GroupByKey})
	if err != nil {
		log.Fatal(err)
	}
	for _, key := range usage.Keys {
		fmt.Println(key.KeyID, key.CreditsUsed)
	}

	status, err := client.Status(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("service", status.Status, "api", status.Components.API)
}

func ExampleBulkService() {
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()

	job, err := client.Bulk.Create(ctx, &emailvalidation.BulkCreateParams{
		Emails: []string{"accepted@sandbox.email-validation.org", "no_mailbox@sandbox.email-validation.org"},
	})
	if err != nil {
		log.Fatal(err)
	}
	job, err = client.Bulk.Wait(ctx, job.ID, &emailvalidation.WaitOptions{
		Interval:   5 * time.Second,
		Timeout:    30 * time.Minute,
		OnProgress: func(j *emailvalidation.BulkJob) { fmt.Println(j.Status, j.Processed) },
	})
	if err != nil {
		log.Fatal(err)
	}
	if job.Status != emailvalidation.BulkJobStatusCompleted {
		log.Fatalf("job ended %s", job.Status)
	}
	csv, err := client.Bulk.Results(ctx, job.ID, &emailvalidation.ResultsOptions{
		RowFilter: emailvalidation.FilterStatuses(emailvalidation.StatusValid),
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(string(csv))
}

func ExampleBulkService_Create_file() {
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	f, err := os.Open("contacts.csv")
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	job, err := client.Bulk.Create(context.Background(), &emailvalidation.BulkCreateParams{
		File:        f,
		ContentType: emailvalidation.ContentTypeCSV,
		ColumnName:  "email",
		HasHeader:   emailvalidation.Bool(true),
		Start:       emailvalidation.Bool(false), // it waits in ready until Start (its own example)
	})
	if err != nil {
		log.Fatal(err)
	}

	// Start: false: the job is analyzed first, and a start before it is ready answers 409. Poll until it is ready.
	deadline := time.Now().Add(10 * time.Minute)
	for job.Status == emailvalidation.BulkJobStatusAnalyzing && time.Now().Before(deadline) {
		time.Sleep(5 * time.Second)
		if job, err = client.Bulk.Get(context.Background(), job.ID); err != nil {
			log.Fatal(err)
		}
	}
	if job.Status != emailvalidation.BulkJobStatusReady {
		log.Fatalf("not ready: %s", job.Status) // still analyzing at the deadline, or failed
	}

	if job.UniqueEmails != nil {
		fmt.Println(job.ID+":", *job.UniqueEmails, "addresses to check")
	}
}

// Start spends credits, so it is a step of its own, after a look at the number the job counted.
func ExampleBulkService_Start() {
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	id := "job_3Fv8QpL2xM7nC1rT9kW4yB" // the id printed above
	if _, err := client.Bulk.Start(ctx, id); err != nil {
		log.Fatal(err)
	}
	job, err := client.Bulk.Wait(ctx, id, nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(job.Status)
}

func ExampleBulkService_ResultsStream() {
	// The timeout of a download is an idle timeout: a large file is never cut while it progresses.
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	stream, err := client.Bulk.ResultsStream(context.Background(), "job_3Fv8QpL2xM7nC1rT9kW4yB", nil)
	if err != nil {
		log.Fatal(err)
	}
	defer stream.Close()
	out, err := os.Create("results.csv")
	if err != nil {
		log.Fatal(err)
	}
	defer out.Close()
	if _, err := io.Copy(out, stream); err != nil {
		log.Fatal(err)
	}
}

func ExampleBulkService_Download() {
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	// The download goes into results.csv.<job id>.all-original-escaped.part and replaces results.csv when complete.
	// After a failure results.csv is unchanged, and the same call resumes the partial file.
	size, err := client.Bulk.Download(context.Background(), "job_3Fv8QpL2xM7nC1rT9kW4yB", "results.csv", nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(size, "bytes")
}

func ExampleWithRequestTimeout() {
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	ctx := emailvalidation.WithRequestTimeout(context.Background(), 5*time.Second) // this call only
	if _, err := client.Credits(ctx); err != nil {
		log.Fatal(err)
	}
}

func ExampleHeadersFromMap() {
	headers := emailvalidation.HeadersFromMap(map[string]string{
		"webhook-id":        "msg_p5jXN8AQM9LWM0D4loKWxJek",
		"webhook-timestamp": "1614265330",
		"webhook-signature": "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=",
	})
	_, err := emailvalidation.VerifyWebhook([]byte(`{"test": 2432232314}`), headers, os.Getenv("EV_WEBHOOK_SECRET"), nil)
	fmt.Println(err)
}

func ExampleVerifyWebhook() {
	secret := os.Getenv("EV_WEBHOOK_SECRET") // whsec_…
	http.HandleFunc("/webhooks/email-validation", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20)) // the raw body, at most 1 MB, before any JSON parsing
		if err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		event, err := emailvalidation.VerifyWebhook(body, r.Header, secret, nil)
		if err != nil {
			http.Error(w, "invalid signature", http.StatusBadRequest)
			return
		}
		// Deduplicate on r.Header.Get("webhook-id"): retries reuse it.
		switch event.Type {
		case emailvalidation.WebhookBulkCompleted, emailvalidation.WebhookBulkFailed:
			data, err := event.BulkData()
			if err == nil {
				fmt.Println("job", data.JobID, data.Status)
			}
		case emailvalidation.WebhookCreditsLow:
			data, err := event.CreditsLowData()
			if err == nil {
				fmt.Println("balance", data.Balance)
			}
		case emailvalidation.WebhookTest:
			// "Send test" in the dashboard
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// loggingTransport wraps the default transport. Request's string form hides the key and the body.
type loggingTransport struct {
	next emailvalidation.Transport
}

func (t loggingTransport) Do(ctx context.Context, req *emailvalidation.Request) (*emailvalidation.Response, error) {
	log.Println("sending", req) // e.g. Request{POST https://api.email-validation.org/v1/validate, headers and body hidden}
	return t.next.Do(ctx, req)
}

func ExampleWithTransport() {
	proxied := &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"),
		emailvalidation.WithTransport(loggingTransport{next: emailvalidation.NewHTTPTransport(proxied)}))
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()
}
